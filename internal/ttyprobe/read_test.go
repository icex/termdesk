package ttyprobe

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/term"
	"github.com/creack/pty"
)

// Three questions and the patterns of their answers.
const (
	position, isPosition = "\x1b[6n", `\x1b\[\d+;\d+R`
	features, isFeatures = "\x1b[c", `\x1b\[\?[\d;]*c`
	graphics, isGraphics = "\x1b_Ga=q\x1b\\", `\x1b_G[^\x1b]*\x1b\\`
)

// openTerminal returns both ends of a terminal in raw mode: the user types at host.
func openTerminal(t *testing.T) (host, tty *os.File) {
	t.Helper()
	host, tty, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := term.MakeRaw(tty.Fd()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		host.Close()
		tty.Close()
		missing = nil
		Typed(nil)
	})
	return host, tty
}

// send lets the pieces arrive at the other end of a terminal one after the other. It
// closes the channel after the last one.
func send(host *os.File, pieces ...string) <-chan struct{} {
	sent := make(chan struct{})
	go func() {
		defer close(sent)
		for _, piece := range pieces {
			time.Sleep(5 * time.Millisecond)
			host.WriteString(piece)
		}
	}()
	return sent
}

func TestInheritedTTYProbeTimeoutAndFragmentedResponse(t *testing.T) {
	host, tty := openTerminal(t)
	start := time.Now()
	if data := Ask(tty, tty, position, isPosition, 30*time.Millisecond); len(data) != 0 || time.Since(start) > 300*time.Millisecond {
		t.Fatal("TTY read did not time out")
	}
	send(host, "\x1b[?62;", "4c")
	if data := Ask(tty, tty, features, isFeatures, time.Second); string(data) != "\x1b[?62;4c" {
		t.Fatalf("fragmented response lost: %q", data)
	}
}

func TestAnswerAndTypedText(t *testing.T) {
	for name, tt := range map[string]struct {
		input         []string
		answer, typed string
	}{
		"only the answer":           {[]string{"\x1b[24;3R"}, "\x1b[24;3R", ""},
		"typed before":              {[]string{"ls\r\x1b[24;3R"}, "\x1b[24;3R", "ls\r"},
		"typed after":               {[]string{"\x1b[24;3Rls\r"}, "\x1b[24;3R", "ls\r"},
		"before and after":          {[]string{"l", "s\x1b[24;3R\r"}, "\x1b[24;3R", "ls\r"},
		"letters of the answer":     {[]string{"R;3R", "\x1b[24;3R", "R"}, "\x1b[24;3R", "R;3RR"},
		"in pieces":                 {[]string{"l\x1b", "[", "24", ";3", "Rs"}, "\x1b[24;3R", "ls"},
		"no answer":                 {[]string{"R", "ls\r"}, "", "Rls\r"},
		"other keys":                {[]string{"\x1b[R\x1bOR\x1b[A", "\x1b[24;3R", "\x1b[1;5C"}, "\x1b[24;3R", "\x1b[R\x1bOR\x1b[A\x1b[1;5C"},
		"after escape":              {[]string{"\x1b", "\x1b[24;3R"}, "\x1b[24;3R", "\x1b"},
		"after half a sequence":     {[]string{"\x1b[1;", "\x1b[24;3R", "\x1b]"}, "\x1b[24;3R", "\x1b[1;\x1b]"},
		"in a paste":                {[]string{"\x1b[200~one\r", "\x1b[24;3R", "R\x1b[201~"}, "\x1b[24;3R", "\x1b[200~one\rR\x1b[201~"},
		"other reports":             {[]string{"\x1b[<35;1;2M\x1b[I\x1b[?62;4c", "\x1b[24;3R"}, "\x1b[24;3R", "\x1b[<35;1;2M\x1b[I\x1b[?62;4c"},
		"characters cut in two":     {[]string{"\xe6\xbc", "\xa2\xc4", "\x9b\x1b[24;3R", "é"}, "\x1b[24;3R", "漢ěé"},
		"not UTF-8":                 {[]string{"\xff\x80\xe9", "\x1b[24;3R", "\x90\x9d"}, "\x1b[24;3R", "\xff\x80\xe9\x90\x9d"},
		"two answers, one question": {[]string{"\x1b[24;3R\x1b[1;2R"}, "\x1b[24;3R", "\x1b[1;2R"},
	} {
		t.Run(name, func(t *testing.T) {
			host, tty := openTerminal(t)
			sent := send(host, tt.input...)
			timeout := 10 * time.Second
			if tt.answer == "" {
				timeout = 10 * time.Millisecond
			}
			answer := Ask(tty, tty, position, isPosition, timeout)
			<-sent
			Ask(tty, tty, graphics, isGraphics, 20*time.Millisecond) // reads the rest
			typed := Typed(nil)
			if string(answer) != tt.answer || string(typed) != tt.typed {
				t.Errorf("got %q and typed %q, want %q and %q", answer, typed, tt.answer, tt.typed)
			}
			if again := Typed(nil); len(again) != 0 {
				t.Errorf("%q is returned a second time", again)
			}
		})
	}
}

// Some answers are strings, which end with ESC \ and not with a letter.
func TestAnswerThatIsAString(t *testing.T) {
	const answer = "\x1b_Gi=1;OK\x1b\\"
	for typed, input := range map[string][]string{
		"ab":           {"a", answer, "b"},
		"":             {"\x1b_Gi=1;O", "K\x1b", "\\"},
		"\x1b":         {answer + "\x1b"},
		"\x1b_hi":      {"\x1b_h", "i\x1b", answer[1:]}, // Alt+_ and text
		"\\\x1b\\\x1b": {"\\\x1b\\" + answer, "\x1b"},
	} {
		host, tty := openTerminal(t)
		sent := send(host, input...)
		got := Ask(tty, tty, graphics, isGraphics, 10*time.Second)
		<-sent
		Ask(tty, tty, features, isFeatures, 20*time.Millisecond) // reads the rest
		if rest := Typed(nil); string(got) != answer || string(rest) != typed {
			t.Errorf("of %q the answer is %q and typed is %q", input, got, rest)
		}
	}
}

// On a slow connection the answer comes when the next question has been asked, or later.
// It must not be taken for something that was typed: ESC[1;2R is a key, too.
func TestLateAnswers(t *testing.T) {
	host, tty := openTerminal(t)
	host.WriteString("a\x1b[1;")
	if answer := Ask(tty, tty, position, isPosition, 10*time.Millisecond); answer != nil {
		t.Errorf("half an answer is %q", answer)
	}
	host.WriteString("2Rb\x1b[?62;4cc")
	if answer := Ask(tty, tty, features, isFeatures, time.Second); string(answer) != "\x1b[?62;4c" {
		t.Errorf("got %q", answer)
	}
	if answer := Ask(tty, tty, position, isPosition, 10*time.Millisecond); answer != nil {
		t.Errorf("got %q without an answer", answer)
	}
	if answer := Ask(tty, tty, features, isFeatures, 10*time.Millisecond); answer != nil {
		t.Errorf("got %q without an answer", answer)
	}
	if typed := Typed(nil); string(typed) != "abc" {
		t.Errorf("typed is %q", typed)
	}

	for _, tt := range []struct{ input, typed string }{
		{"d", "d"},
		{"e\x1b[?62;4cf", "ef"},
		{"\x1b", "\x1b"}, // is not held back, although it may be the start of an answer
		{"\x1b[1;2R", ""},
		{"\x1b[1;2R\x1b[?62;4c", "\x1b[1;2R\x1b[?62;4c"}, // every question has one answer
	} {
		if typed := Typed([]byte(tt.input)); string(typed) != tt.typed {
			t.Errorf("of %q typed is %q, want %q", tt.input, typed, tt.typed)
		}
	}
}

// A terminal that does not answer at all must not cost the user a key for ever.
func TestAnswersAreNotExpectedForever(t *testing.T) {
	defer func(d time.Duration) { latest = d }(latest)
	latest = 20 * time.Millisecond
	_, tty := openTerminal(t)
	Ask(tty, tty, position, isPosition, time.Millisecond)
	time.Sleep(latest)
	if typed := Typed([]byte("\x1b[1;2R")); string(typed) != "\x1b[1;2R" {
		t.Errorf("Shift+F3 has become %q", typed)
	}
}

func TestTimeIsNotUpWithinAnAnswer(t *testing.T) {
	defer func(d time.Duration) { restTimeout = d }(restTimeout)
	restTimeout = 10 * time.Second
	host, tty := openTerminal(t)
	host.WriteString("k\x1b[24")
	send(host, ";", "3", "R")
	if answer := Ask(tty, tty, position, isPosition, time.Millisecond); string(answer) != "\x1b[24;3R" {
		t.Errorf("got %q", answer)
	}
	if typed := Typed(nil); string(typed) != "k" {
		t.Errorf("typed is %q", typed)
	}
}

// Everything that a key sends may be the start of an answer.
func TestTimeIsUpWhileAKeyIsHeldDown(t *testing.T) {
	host, tty := openTerminal(t)
	host.WriteString("\x1b")
	send(host, strings.Split(strings.Repeat("\x1b", 400), "")...) // for two seconds
	start := time.Now()
	Ask(tty, tty, position, isPosition, 20*time.Millisecond)
	if took := time.Since(start); took > time.Second {
		t.Errorf("waited for %v", took)
	}
	if typed := Typed(nil); !bytes.HasPrefix(typed, []byte("\x1b")) {
		t.Errorf("typed is %q", typed)
	}
}

// Somebody pastes a lot while the terminal is asked.
func TestMuchInput(t *testing.T) {
	for name, line := range map[string]string{
		"text":            strings.Repeat("some text ", 9) + "R\r",
		"without an end":  "\x1b]" + strings.Repeat("a", 90),
		"only characters": strings.Repeat("漢", 30),
	} {
		t.Run(name, func(t *testing.T) {
			host, tty := openTerminal(t)
			paste := strings.Repeat(line, 3000)
			if name == "without an end" {
				paste = line + strings.Repeat("a", 270000)
			}
			go host.WriteString(paste + "\x1b[24;3R")
			start := time.Now()
			answer := Ask(tty, tty, position, isPosition, 10*time.Second)
			if took := time.Since(start); took > 5*time.Second {
				t.Errorf("took %v", took)
			}
			if string(answer) != "\x1b[24;3R" {
				t.Errorf("got %.100q", answer)
			}
			if typed := string(Typed(nil)); typed != paste {
				t.Errorf("%d of %d bytes are left, or others", len(typed), len(paste))
			}
		})
	}
}

func TestTerminalThatIsGone(t *testing.T) {
	host, tty := openTerminal(t)
	go func() {
		host.Read(make([]byte, 16)) // the question
		host.Close()
	}()
	start := time.Now()
	if answer := Ask(tty, tty, position, isPosition, 10*time.Second); answer != nil {
		t.Errorf("got %q", answer)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("waited for %v", took)
	}
}
