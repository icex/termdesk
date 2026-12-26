package session

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

func TestInputStream(t *testing.T) {
	for _, tt := range []struct {
		name, input   string
		pasting, torn bool
	}{
		{"nothing", "", false, false},
		{"text", "ls é漢\r", false, false},
		{"half a character", "\xe6\xbc", false, true},
		{"arrow key", "\x1b[A", false, false},
		{"half an arrow key", "\x1b[", false, true},
		{"escape", "\x1b", false, true},
		{"F1", "\x1bOP", false, false},
		{"half of F1", "\x1bO", false, true},
		{"mouse", "\x1b[<35;10;20M", false, false},
		{"half a mouse report", "\x1b[<35;1", false, true},
		{"color report", "\x1b]11;rgb:1/2/3\x1b\\", false, false},
		{"half a color report", "\x1b]11;rgb:1/2", false, true},
		{"color report that stops inside of its end", "\x1b]11;rgb:1/2/3\x1b", false, true},
		{"paste", "\x1b[200~text\r\x1b[201~", false, false},
		{"half a paste", "\x1b[200~text\r", true, false},
		{"paste that stops inside of a character", "\x1b[200~\xe6", true, false},
		{"paste that stops inside of its end", "\x1b[200~text\x1b[201", true, true},
		{"typed after a paste", "\x1b[200~text\x1b[201~k", false, false},
		{"second paste", "\x1b[200~1\x1b[201~\x1b[200~2", true, false},
		{"half a paste with an unfinished title", "\x1b[200~\x1b]0;t", true, false},
		{"typed after such a paste", "\x1b[200~\x1b]0;t\x1b[201~k", false, false},
		{"clipboard", "\x1b]52;c;dGV4dA==\x1b\\", false, false},
		{"half a clipboard", "\x1b]52;c;dGV4", false, true},
		{"clipboard that stops inside of its end", "\x1b]52;c;dGV4dA==\x1b", false, true},
		{"cancelled clipboard", "\x1b]52;c;dGV4\x18", false, false},
		{"half a paste with a mark that only the decoder knows", "\x1b[200;1~text", true, false},
		{"typed after such a paste", "\x1b[200;1~text\x1b[201;1~k", false, false},
	} {
		for split := range len(tt.input) + 1 {
			var in inputStream
			in.track([]byte(tt.input[:split]))
			in.track([]byte(tt.input[split:]))
			if in.inPaste() != tt.pasting || in.torn() != tt.torn {
				t.Errorf("%s, split at %d: pasting %v, torn %v", tt.name, split, in.inPaste(), in.torn())
			}
		}
	}
}

// Escape may be a key or the start of one. Like the app, wait for the rest, but not
// for long, and take what follows for something of its own.
func TestInputStreamDoesNotWaitForever(t *testing.T) {
	for _, start := range []string{"\x1b", "\x1b]", "\x1bO", "\xc3"} {
		var in inputStream
		in.track([]byte(start))
		if !in.torn() {
			t.Errorf("%q: the rest is not waited for", start)
		}
		time.Sleep(keyTimeout + 10*time.Millisecond)
		if in.torn() {
			t.Errorf("%q: still waiting", start)
		}
		in.track([]byte("k"))
		if in.torn() {
			t.Errorf("%q: the next key passes for the rest", start)
		}
		if got := appEvents(t, start+inputEnd); got[len(got)-1] != appEvents(t, inputEnd)[0] {
			t.Errorf("%q: the app does not notice the end of the input: %#v", start, got)
		}
	}
	var in inputStream
	in.track([]byte("\x1b[200~text\x1b[20"))
	time.Sleep(keyTimeout + 10*time.Millisecond)
	if in.torn() {
		t.Error("still waiting for the end of a paste")
	}
	if in.track([]byte("1~")); in.inPaste() {
		t.Error("the end of a paste is missed if it comes slowly")
	}
}

// The end of the server is the end of all programs, so no input may cause that. The
// decoder reads past the end of the 8-bit form of an old mouse report.
func TestInputStreamSurvivesGarbage(t *testing.T) {
	for n := range 64 {
		var in inputStream
		in.track([]byte(strings.Repeat("k", n) + "\x9bM\n] "))
		in.track([]byte("\x1b[200~"))
		if !in.inPaste() {
			t.Errorf("after %d keys: the paste is not noticed", n)
		}
	}
}

// pause is a piece of input that never comes: the app stops waiting for it. After a short
// one the server still waits.
const pause, shortPause = "a pause", "a short pause"

// pieces is the input of the app when each read gets only one piece of it.
type pieces struct {
	*Input
	keyboard *os.File
	next     []string
	plain    bool // without the filter
}

func (p *pieces) Read(buf []byte) (int, error) {
	if len(p.next) > 0 && (p.next[0] == pause || p.next[0] == shortPause) {
		time.Sleep(map[string]time.Duration{pause: keyTimeout, shortPause: uv.DefaultEscTimeout}[p.next[0]] + 10*time.Millisecond)
		p.next = p.next[1:]
	}
	if len(p.next) == 0 {
		p.keyboard.Close()
	} else {
		p.keyboard.WriteString(p.next[0])
		p.next = p.next[1:]
	}
	if p.plain {
		return p.File.Read(buf)
	}
	return p.Input.Read(buf)
}

// appEvents returns what the app gets for its whole input, which comes in pieces.
func appEvents(t *testing.T, input ...string) []uv.Event {
	t.Helper()
	return decode(t, false, input)
}

// decode returns what the decoder makes of input, with the filter or without it.
func decode(t *testing.T, plain bool, input []string) (events []uv.Event) {
	t.Helper()
	input = slices.DeleteFunc(slices.Clone(input), func(piece string) bool { return piece == "" })
	for range 100 {
		r, keyboard, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		in, start := NewInput(r), time.Now()
		events = readEvents(t, in, &pieces{in, keyboard, input, plain})
		r.Close()
		limit := uv.DefaultEscTimeout
		if slices.Contains(input, shortPause) {
			limit = keyTimeout
		}
		if slices.Contains(input, pause) || time.Since(start) < limit {
			return events
		}
	}
	t.Fatal("the machine is too slow to type a key in time")
	return nil
}

// readEvents returns what the app gets from r, which reads from in, until that ends.
func readEvents(t *testing.T, in *Input, r io.Reader) (events []uv.Event) {
	t.Helper()
	ch := make(chan uv.Event)
	ended := make(chan error, 1)
	go func() {
		defer close(ch)
		defer func() {
			if reason := recover(); reason != nil {
				ended <- fmt.Errorf("the app has ended: %v", reason)
			}
		}()
		ended <- uv.NewTerminalReader(r, "xterm-256color").StreamEvents(context.Background(), ch)
	}()
	for event := range ch {
		switch e := event.(type) {
		case uv.PasteStartEvent, uv.PasteEndEvent:
			continue // the app does not use them
		case uv.PasteEvent:
			event = uv.PasteEvent{Content: in.Text(e.Content)}
		case uv.ClipboardEvent:
			e.Content = in.Text(e.Content)
			event = e
		}
		events = append(events, event)
	}
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	return events
}

// describe returns events in a form that can be read and compared.
func describe(events []uv.Event) string {
	var all []string
	for _, event := range events {
		switch event := event.(type) {
		case uv.KeyPressEvent:
			all = append(all, event.String())
		case uv.PasteEvent:
			all = append(all, fmt.Sprintf("paste%q", event.Content))
		case uv.ClipboardEvent:
			all = append(all, fmt.Sprintf("%c%q", event.Selection, event.Content))
		default:
			all = append(all, fmt.Sprintf("%#v", event))
		}
	}
	return strings.Join(all, " ")
}

// Text that is copied from a terminal or from a file with colors can contain anything.
// Nothing of it may get lost, and what is typed after it does not belong to it.
func TestPastesArriveWhole(t *testing.T) {
	for _, tt := range []struct{ input, want string }{
		{"a\x1b[200~one\r\ntwo\ttab é漢\x1b[201~b", `a paste"one\r\ntwo\ttab é漢" b`},
		{"\x1b[200~\x1b]0;title\x1b[201~k", `paste"\x1b]0;title" k`},
		{"\x1b[200~\x1bP1$r\x1b[201~k\x1b[A", `paste"\x1bP1$r" k up`},
		{"\x1b[200~\x1b_G \x1b^ \x1bX \x1b]\x1b[201~k", `paste"\x1b_G \x1b^ \x1bX \x1b]" k`},
		{"\x1b[200~\x1b[31mred\x1b[m\x1b[A\x1bOP\x1bx\x1b[201~k", `paste"\x1b[31mred\x1b[m\x1b[A\x1bOP\x1bx" k`},
		{"\x1b[200~\x90not \x9d0;UTF-8\xe6\x9b\x1b[201~k", `paste"not 0;UTF-8" k`},
		{"\x1b[200~\x1b[200~\x1b[20\x1b[201 \x1b\x1b[201~k", `paste"\x1b[200~\x1b[20\x1b[201 \x1b" k`},
		{"\x1b[200~\x1b[201~\x1b[200~1\x1b[201~\x1b[200~2\x1b[201~k", `paste"" paste"1" paste"2" k`},
		{"\x1b[200~0\x1b[201~0\x1b[200~1\x1b[201~1", `paste"0" 0 paste"1" 1`},
		// The app takes the start mark for the end of this title, and types the rest.
		{"\x1b]0;t\x1b[200~x\x1b[201~k", `[ 2 0 0 ~ paste"x" k`},
		// Only the decoder knows this start mark.
		{"\x1b[200;1~a\x1b[200~\x1b[A\x1b[201~k", `paste"a\x1b[A" k`},
	} {
		for split := range len(tt.input) + 1 {
			if got := describe(appEvents(t, tt.input[:split], tt.input[split:])); got != tt.want {
				t.Errorf("%q, split at %d:\n got %s\nwant %s", tt.input, split, got, tt.want)
				break
			}
		}
	}
}

func TestRandomPastesArriveWhole(t *testing.T) {
	keys := map[string]string{"a": "a", "7": "7", "é": "é", "\r": "enter", "\x1b[A": "up", "\x1b[1;5C": "ctrl+right", "": ""}
	typed := slices.Sorted(maps.Keys(keys))
	parts := []string{
		"text", "é漢", "\r\n", "\t", "\x00", "\a", "\x18", "0", "1~", // text and controls
		"\x1b]", "\x1b]0;t", "\x1bP", "\x1bP1$r", "\x1b_G", "\x1b^", "\x1bX", "\x1bO", // unfinished sequences
		"\x90", "\x98", "\x9b", "\x9bM!!!", "\x9c", "\x9d", "\x9e", "\x9f", "\xe6\xbc", "\xc3", "\xf0\x9f", // not UTF-8
		"\x1b[200~", "\x1b", "\x1b[", "\x1b[2", "\x1b[20", "\x1b[201", "\x1b[201;1~", // almost marks
		"\x1b[31m", "\x1b[A", "\x1b[<0;1M", "\x1b]0;t\a", "\x1b\\", "\x1b[65;30;97;1;0;1_", "\x1b[0;0;65;1;0;1_", // complete sequences
	}
	random := rand.New(rand.NewPCG(3, 4))
	for range 5000 {
		var input string
		var want []string
		for range 1 + random.IntN(4) {
			key := typed[random.IntN(len(typed))]
			var text string
			for range random.IntN(12) {
				text += parts[random.IntN(len(parts))]
			}
			for strings.Contains(text, ansi.BracketedPasteEnd) {
				text = strings.ReplaceAll(text, ansi.BracketedPasteEnd, "")
			}
			input += key + ansi.BracketedPasteStart + text + ansi.BracketedPasteEnd
			want = append(want, keys[key], fmt.Sprintf("paste%q", strings.ToValidUTF8(text, "")))
		}
		input += "k"
		want = slices.DeleteFunc(append(want, "k"), func(event string) bool { return event == "" })

		var cut []string
		for rest := input; rest != ""; {
			n := 1 + random.IntN(min(40, len(rest)))
			cut, rest = append(cut, rest[:n]), rest[n:]
		}
		if got, want := describe(appEvents(t, cut...)), strings.Join(want, " "); got != want {
			t.Fatalf("%q:\n got %s\nwant %s", cut, got, want)
		}
	}
}

// Each of them gets longer on its way to the decoder, and has to find its own text.
func TestManyPastesAtOnce(t *testing.T) {
	var input string
	var want []uv.Event
	for i := range 3000 {
		text := strings.Repeat(fmt.Sprint(i), i%3)
		input += ansi.BracketedPasteStart + text + ansi.BracketedPasteEnd
		want = append(want, uv.PasteEvent{Content: text})
	}
	var pieces []string // a pipe is small if the user has many of them
	for piece := range slices.Chunk([]byte(input), 2000) {
		pieces = append(pieces, string(piece))
	}
	if got := appEvents(t, pieces...); !reflect.DeepEqual(got, want) {
		for i := range want {
			if i >= len(got) || got[i] != want[i] {
				t.Fatalf("%d of %d events, and number %d is wrong: %.200s", len(got), len(want), i, describe(got[min(i, len(got)):]))
			}
		}
	}
}

// Nobody reads again before there is more input, so what is typed must not wait for it.
func TestInputIsPassedOnAtOnce(t *testing.T) {
	r, keyboard, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer keyboard.Close()
	in, buf := NewInput(r), make([]byte, 4096)
	for _, typed := range []string{"\x1b", "\x1b", "[", "20", "0", "k", "\xc3", "\xa9", "\x1b[200", "\x1b[201~", "\x1b"} {
		keyboard.WriteString(typed)
		if n, err := in.Read(buf); err != nil || string(buf[:n]) != typed {
			t.Errorf("%q is read as %q, %v", typed, buf[:n], err)
		}
	}
}

// movingMouse is a terminal in which the user types something and goes on moving the mouse
// until the app has got it.
type movingMouse struct {
	*Input
	typed string
	got   chan struct{}
	moves int
}

func (m *movingMouse) Read(buf []byte) (int, error) {
	input := m.typed
	if m.typed = "\x1b[<35;1;1M"; input == m.typed {
		m.moves++
		select {
		case <-m.got:
			return 0, io.EOF
		case <-time.After(5 * time.Millisecond):
		}
	}
	if m.moves > 200 {
		return 0, io.EOF
	}
	return copy(buf, m.pastes.filter([]byte(input))), nil
}

// The decoder would hold them back as long as there is more input, so a key that is held
// down would have no effect until it is released.
func TestAltKeysDoNotWaitForOtherInput(t *testing.T) {
	for typed, want := range map[string]string{"\x1bb": "alt+b", "\x1b\x7f": "alt+backspace", "\x1b\r": "alt+enter", "\x1bB": "alt+shift+b"} {
		mouse := &movingMouse{Input: NewInput(nil), typed: typed, got: make(chan struct{})}
		events := make(chan uv.Event)
		go func() {
			defer close(events)
			uv.NewTerminalReader(mouse, "xterm-256color").StreamEvents(context.Background(), events)
		}()
		if got := describe([]uv.Event{<-events}); got != want {
			t.Errorf("%q: got %s, want %s", typed, got, want)
		}
		close(mouse.got)
		for range events {
		}
		if mouse.moves > 100 {
			t.Errorf("%s comes after %d moves of the mouse", want, mouse.moves)
		}
	}
}

// ESC and a character are an Alt key, but also the beginning of much else, or its end.
func TestAltKeysKeepTheirMeaning(t *testing.T) {
	inputs := []string{"\x1bb\x1bb\x1b\x1bb\x1b漢\x1b\xc3\x1b", "\x1b[A\x1b\x1b[A\x1b[1;3A\x1b[98;3u", "\x1bOP\x1b\x1bOP",
		"\x1b]11;#000001\x1b\\", "\x1bP>|foot\x1b\\", "\x1b_Gi=1;OK\x1b\\", "\x1b[<35;1;1M\x1b[I"}
	for char := range rune(0x80) {
		inputs = append(inputs, "\x1b"+string(char))
	}
	for _, input := range inputs {
		for _, next := range []string{"", "k"} {
			for split := range len(input) + 1 {
				pieces := []string{input[:split], input[split:] + next}
				if got, want := appEvents(t, pieces...), decode(t, true, pieces); !reflect.DeepEqual(got, want) {
					t.Errorf("%q: got %s, want %s", pieces, describe(got), describe(want))
				}
			}
		}
	}
	if got := describe(appEvents(t, "\x1b", pause, "b")); got != "esc b" {
		t.Errorf("Escape and later b: got %s", got)
	}
}

// Escape is a key of its own when nothing follows, whatever is typed next.
func TestTypedMarkBeginsNoPaste(t *testing.T) {
	for _, tt := range []struct {
		first, second, third, want string
	}{
		{"\x1b", "[", "200~k", "esc [ 2 0 0 ~ k"},
		{"\x1b[", "2", "00~k", "alt+[ 2 0 0 ~ k"},
	} {
		if got := describe(appEvents(t, tt.first, pause, tt.second, pause, tt.third)); got != tt.want {
			t.Errorf("%q, %q, %q: got %s, want %s", tt.first, tt.second, tt.third, got, tt.want)
		}
	}
}

// busyEvents returns what an app gets that is busy: it reads on, but its decoder gets to
// all of that only at the end.
func busyEvents(t *testing.T, input ...string) []uv.Event {
	t.Helper()
	r, keyboard, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	in := NewInput(r)
	got, err := io.ReadAll(&pieces{in, keyboard, input, false})
	if err != nil {
		t.Fatal(err)
	}
	return readEvents(t, in, bytes.NewReader(got))
}

// The app reads the rest of a start mark late if it was busy with the keys before it, or
// if the connection is slow. The text is a paste all the same, not typed input. The rest of
// the mark is typed only behind Escape and Alt+[, which the program has got by then: it
// completes the mark there, or a shell would run the lines.
func TestPasteAfterTornMark(t *testing.T) {
	const mark, end = ansi.BracketedPasteStart, ansi.BracketedPasteEnd
	late := map[int]string{1: "esc [ 2 0 0 ~ ", 2: "alt+[ 2 0 0 ~ "}
	for i := 1; i < len(mark); i++ {
		dropped := "" // the app ignores this
		if i > 2 {
			dropped = fmt.Sprintf("%q ", mark[:i])
			late[i] = dropped
		}
		text := end[i:] + "\x1b]0;one\rtwo" // must not be taken for the end
		paste := fmt.Sprintf("paste%q k", text)
		for _, pause := range []string{pause, shortPause} {
			input := []string{"k" + mark[:i], pause, mark[i:] + text + end + "k"}
			if got, want := describe(appEvents(t, input...)), "k "+late[i]+paste; got != want {
				t.Errorf("the mark is cut at %d by %s:\n got %s\nwant %s", i, pause, got, want)
			}
			if got, want := describe(busyEvents(t, input...)), "k "+dropped+paste; got != want {
				t.Errorf("the mark is cut at %d by %s, and the app is busy:\n got %s\nwant %s", i, pause, got, want)
			}
		}
		var in inputStream
		in.track([]byte(mark[:i]))
		time.Sleep(keyTimeout + 10*time.Millisecond)
		in.track([]byte(mark[i:]))
		if !in.inPaste() {
			t.Errorf("the mark is cut at %d: the server does not notice the paste", i)
		}
	}
	// It may even come in parts if the app has hardly given it up.
	got := describe(appEvents(t, mark[:3], shortPause, mark[3:4], mark[4:]+"text"+end, "k"))
	if want := `"\x1b[2" 0 0 ~ paste"text" k`; got != want {
		t.Errorf("the rest comes in parts:\n got %s\nwant %s", got, want)
	}
}

// iTerm2 cuts a long paste into pieces, and sends what the mouse does in between. Wherever
// that is, the text stays the same, and ends at its mark.
func TestReportsWithinPaste(t *testing.T) {
	const start, text = ansi.BracketedPasteStart, "é漢 \x1b[31mred\x1b[m \x1b\x1b[20M"
	const paste = start + text + ansi.BracketedPasteEnd
	for _, report := range []string{"\x1b[<35;112;40M", "\x1b[<0;1;1m", "\x1b[I", "\x1b[O"} {
		for i := len(start); i < len(paste); i++ {
			for _, input := range [][]string{
				{paste[:i], report, paste[i:] + "k"},
				{paste[:i] + report + report[:2], report[2:] + paste[i:] + "k"},
			} {
				if got, want := describe(appEvents(t, input...)), fmt.Sprintf("paste%q k", text); got != want {
					t.Errorf("%q:\n got %s\nwant %s", input, got, want)
				}
				var in inputStream
				for _, piece := range input {
					in.track([]byte(piece))
				}
				if in.inPaste() {
					t.Errorf("%q: the server waits for the end of the paste", input)
				}
			}
		}
	}
}

// withinAnswerStart tells whether a cut is where the app cannot know yet that an answer
// begins: it may be Alt+].
func withinAnswerStart(input string, cut int) bool {
	for n := 1; n < len(answerStart); n++ {
		if strings.HasSuffix(input[:cut], answerStart[:n]) && strings.HasPrefix(input[cut:], answerStart[n:]) {
			return true
		}
	}
	return false
}

// While the app is busy, the end of the clipboard can have come, but not have reached it.
func TestClipboardArrives(t *testing.T) {
	defer func(d time.Duration) { answerTimeout = d }(answerTimeout)
	tty, terminal, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer tty.Close()
	defer terminal.Close()
	in := NewInput(tty)
	buf := make([]byte, 1000)
	read := func(input string) string {
		io.WriteString(terminal, input)
		n, _ := in.Read(buf)
		return string(buf[:n])
	}
	check := func(when string, want bool) {
		t.Helper()
		if got := in.ClipboardArrives(); got != want {
			t.Errorf("%s: arrives %v", when, got)
		}
	}
	check("at first", false)
	read(answerStart + "c;QU")
	check("after a part", true)
	answer := read("JD\a")
	check("after the end", true)
	_, char, _ := strings.Cut(strings.TrimSuffix(answer, "\a"), ";c;")
	content, err := base64.StdEncoding.DecodeString(char)
	if text := in.Text(string(content)); text != "ABC" || err != nil {
		t.Fatalf("the app gets %q, %v", text, err)
	}
	check("when the app has got it", false)

	read(answerStart + "c;QUJD\a") // the app never gets this one
	answerTimeout = 0
	check("after a long time", false)
}

// The terminal answers with its clipboard. The answer can be long, and on a slow
// connection it comes in pieces, which must not pass for typed keys.
func TestClipboardArrivesWhole(t *testing.T) {
	const begins, text = answerStart, "one\r\ntwo é"
	coded := base64.StdEncoding.EncodeToString([]byte(text))
	for _, tt := range []struct{ input, want string }{
		{begins + "c;" + coded + "\x1b\\k", `c"one\r\ntwo é" k`},
		{begins + "p;" + coded + "\ak\x1b[A", `p"one\r\ntwo é" k up`},
		{begins + "c;\x1b\\k", `c"" k`},
		{begins + ";QQ==\ak", `c"A" k`},
		{begins + "c;QQ==\a" + begins + "c;Qg==\a", `c"A" c"B"`},
		// It has been broken off, and the user goes on.
		{begins + "c;" + coded[:6] + "\x18k", `k`},
		{begins + "c;" + coded[:6] + "\rk", `enter k`},
		{begins + "c;" + coded[:6] + "\x03k", `ctrl+c k`},
		{begins + "c;" + coded[:6] + "漢k", `漢 k`},
		{begins + "c;" + coded[:6] + "\x1b[Ak", `up k`},
		{begins + "c;" + coded[:6] + "\x1b[200~x\x1b[201~k", `paste"x" k`},
		{begins + "c;" + coded[:6] + begins + "c;QQ==\ak", `c"A" k`},
		// The text of a paste is no answer.
		{"\x1b[200~" + begins + "c;QQ==\a\x1b[201~k", `paste"\x1b]52;c;QQ==\a" k`},
	} {
		middle := strings.Index(tt.input, begins) + len(begins) + 4
		for split := range len(tt.input) {
			for _, piece := range []string{"", pause} {
				if withinAnswerStart(tt.input, split) || piece == pause && split != middle {
					continue
				}
				if got := describe(appEvents(t, tt.input[:split], piece, tt.input[split:])); got != tt.want {
					t.Errorf("%q, split at %d, pause %v:\n got %s\nwant %s", tt.input, split, piece == pause, got, tt.want)
				}
			}
		}
	}

	long := strings.Repeat("a line of text\r", 3<<20/15)
	var input []string
	for piece := range slices.Chunk([]byte(begins+"c;"+base64.StdEncoding.EncodeToString([]byte(long))+"\a"), 2000) { // as much as one read gets
		input = append(input, string(piece))
	}
	start := time.Now()
	got := decode(t, false, append(input, "k", pause))
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("%d MB took %v", len(long)>>20, took)
	}
	if len(got) != 2 || got[0] != (uv.ClipboardEvent{Content: long, Selection: 'c'}) {
		t.Errorf("%d events: %.200s", len(got), describe(got))
	}
}

// Nothing but the next input ends an answer that is broken off.
func TestBrokenAnswerIsGivenUp(t *testing.T) {
	defer func(d time.Duration) { answerTimeout = d }(answerTimeout)
	answerTimeout = keyTimeout / 2 // less than a pause
	const broken = answerStart + "c;b25l"
	if got := describe(appEvents(t, "a"+broken, pause, "ls\r", "ls\r")); got != "a l s enter l s enter" {
		t.Errorf("the app gets %s", got)
	}
	// Nothing of it gets into the next paste.
	if got := describe(appEvents(t, broken, pause, "\x1b[200~text\x1b[201~", "k")); got != `paste"text" k` {
		t.Errorf("the app gets %s", got)
	}
	// The server cancels it if the client goes away at that moment.
	if got := describe(appEvents(t, "a"+broken, pause, answerCancel, "k")); got != "a k" {
		t.Errorf("the app gets %s", got)
	}
	var in inputStream
	in.track([]byte(broken))
	if !in.torn() {
		t.Error("the rest is not waited for")
	}
	time.Sleep(answerTimeout + 10*time.Millisecond)
	if in.torn() {
		t.Error("still waiting")
	}
}

// A paste can be as long as the user likes, and nothing of it stays in the reader.
func TestHugePastes(t *testing.T) {
	r, keyboard, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	text := strings.Repeat("\x1b[31ma red line\x1b[m\r", 5<<20/20)
	const pastes = 10
	go func() {
		for range pastes {
			io.WriteString(keyboard, "a"+ansi.BracketedPasteStart+text+ansi.BracketedPasteEnd)
		}
		keyboard.Close()
	}()
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	in, start := NewInput(r), time.Now()
	events := readEvents(t, in, in)
	if took := time.Since(start); took > 30*time.Second {
		t.Errorf("%d MB took %v", pastes*len(text)>>20, took)
	}
	if len(events) != 2*pastes {
		t.Fatalf("got %d events", len(events))
	}
	for i := range pastes {
		if key, paste := describe(events[2*i:2*i+1]), events[2*i+1]; key != "a" || paste != (uv.PasteEvent{Content: text}) {
			t.Fatalf("paste %d is not whole", i)
		}
	}
	events = nil
	runtime.GC()
	runtime.ReadMemStats(&after)
	if left := int64(after.HeapAlloc) - int64(before.HeapAlloc); left > 1<<20 {
		t.Errorf("%d KB are left of %d", left>>10, pastes*len(text)>>10)
	}
	runtime.KeepAlive(in)
}

// The end of the app is the end of all programs, and the decoder reads past the end of
// the 8-bit form of an old mouse report. It can be noise, or text that is not UTF-8.
func TestOldMouseReportDoesNotEndTheApp(t *testing.T) {
	for _, input := range []string{"\x9bM!!!", "a\x9b\x9bM!!!", "\x1b\x9bM!!!", "\xe7\x9bM!!!", "\x1b[M#\x9bM!!!"} {
		for split := range len(input) + 1 {
			got := describe(appEvents(t, input[:split], input[split:], "k"))
			if !strings.HasSuffix(got, " k") {
				t.Errorf("%q, split at %d: the next key is lost: %s", input, split, got)
			}
		}
	}
	if got := describe(appEvents(t, "\xe7", pause, "\x9bM!!!", "k")); !strings.HasSuffix(got, " k") {
		t.Errorf("after half a character: the next key is lost: %s", got)
	}
}

// Characters can end with the same byte, and the position in a report as well. Nothing
// of that may get lost, wherever a read ends.
func TestInputLikeOldMouseReport(t *testing.T) {
	for _, tt := range []struct{ input, want string }{
		{"ěM!!!盛M!!!", "ě M ! ! ! 盛 M ! ! !"},
		{"ěM漢ěMa漢", "ě M 漢 ě M a 漢"},
		{"盛M\x1b[A盛Ma\x1b[A盛Mab\x1b[A", "盛 M up 盛 M a up 盛 M a b up"},
	} {
		for first := range len(tt.input) + 1 {
			for second := range len(tt.input) - first + 1 {
				second += first
				events := appEvents(t, tt.input[:first], tt.input[first:second], tt.input[second:])
				events = slices.DeleteFunc(events, func(event uv.Event) bool {
					_, ignored := event.(uv.UnknownCsiEvent)
					return ignored
				})
				if got := describe(events); got != tt.want {
					t.Fatalf("%q, split at %d and %d:\n got %s\nwant %s", tt.input, first, second, got, tt.want)
				}
			}
		}
	}
	want := uv.MouseMotionEvent{X: 0x9b - 33, Y: 'M' - 33, Button: uv.MouseNone}
	if got := appEvents(t, "\x1b[MC\x9bM"); len(got) == 0 || got[0] != want {
		t.Errorf("got %#v, want %#v", got, want)
	}
}

// Whatever comes in, the app goes on, and gets a key that is typed later.
func TestNoise(t *testing.T) {
	const begins = "\x1b\x9b[]MPX0;~" // sequences
	random := rand.New(rand.NewPCG(5, 6))
	for range 20000 {
		var noise []string
		for range 1 + random.IntN(4) {
			piece := make([]byte, 1+random.IntN(16))
			for i := range piece {
				piece[i] = byte(random.Uint32())
				if random.IntN(3) == 0 {
					piece[i] = begins[random.IntN(len(begins))]
				}
				if piece[i] == '_' {
					piece[i] = 'M' // the decoder loses input after a key of the Windows console
				}
			}
			noise = append(noise, string(piece))
		}
		got := appEvents(t, append(noise, ansi.BracketedPasteEnd, "k")...)
		if len(got) == 0 || describe(got[len(got)-1:]) != "k" {
			t.Errorf("%q: the next key is lost: %s", noise, describe(got))
		}
	}
}

// The rest of a paste never comes when the client is gone. Whatever it has sent, the
// keys of the next one are keys.
func TestInputOfLostClientEnds(t *testing.T) {
	const input = "a\x1b[200~one\x1b]0;two\x1b[201 \x90\x1b[201~b\x1b]52;c;b25lIHR3bw==\x1b\\b"
	for cut := range len(input) + 1 {
		if withinAnswerStart(input, cut) {
			continue
		}
		tty, ptmx, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		s := &Server{ptmx: ptmx}
		for _, typed := range []string{input[:cut], "\rk"} {
			client, conn := net.Pipe()
			go func() {
				WriteMsg(client, MsgInput, []byte(typed))
				client.Close()
			}()
			s.handleClient(conn)
		}
		ptmx.Close()
		in := NewInput(tty)
		if got := describe(readEvents(t, in, in)); !strings.HasSuffix(got, "enter k") {
			t.Errorf("after %q the next client types enter and k, the app gets %s", input[:cut], got)
		}
		tty.Close()
	}
}

// If the input is interrupted where it may be, and what follows goes to another
// app, both together must get the same as one app alone.
func TestInterruptedInputKeepsItsMeaning(t *testing.T) {
	mark := appEvents(t, inputEnd)
	if len(mark) != 1 {
		t.Fatalf("the end of the input is read as %#v", mark)
	}
	for _, input := range []string{
		"ls -l é漢\r\x03\x7f\t",
		"a\x1b[A\x1b[1;5C\x1bOPb\x1b[15~\x1bx\x1b[27;2;13~\x1b[97;5u",
		"\x1b[<35;10;20M\x1b[<0;10;20m\x1b[I\x1b[O",
		"\x1b]11;rgb:11/22/33\x1b\\k\x1b]52;c;aGk=\x07k\x1bP1$r0m\x1b\\k\x1b_Gi=1;OK\x1b\\k\x1b[?62;4ck",
		"a\x1b[200~one\rtwo\ttab é漢\x1b[201~b",
		"\x1b[200~\x1b[201~\x1b[200~second\x1b[201~",
		"\x1b[200~x\x1b\x1b[31mred\x1b[A\x1b[200~\x03\x1b\x1b[201~k",
		"a\x1b[200~\x1b]0;t\x1b[201~\x1b[200~\x90\xc3\x1b[201~b",
	} {
		want, interrupted := appEvents(t, input), 0
		for split := range len(input) + 1 {
			var in inputStream
			in.track([]byte(input[:split]))
			if in.inPaste() || in.torn() {
				continue
			}
			interrupted++
			before := appEvents(t, input[:split]+inputEnd)
			if len(before) == 0 || !reflect.DeepEqual(before[len(before)-1], mark[0]) {
				t.Errorf("%q, interrupted at %d: the end is not noticed: %#v", input, split, before)
				continue
			}
			if got := append(before[:len(before)-1], appEvents(t, input[split:])...); !reflect.DeepEqual(got, want) {
				t.Errorf("%q, interrupted at %d:\n got %#v\nwant %#v", input, split, got, want)
			}
		}
		if interrupted < 3 {
			t.Errorf("%q can be interrupted at %d places", input, interrupted)
		}
	}
}

// openPaste tells from the marks alone whether an input stops within a paste.
func openPaste(input string) bool {
	mark, other := ansi.BracketedPasteStart, ansi.BracketedPasteEnd
	for {
		_, rest, found := strings.Cut(input, mark)
		if !found {
			return mark == ansi.BracketedPasteEnd
		}
		input, mark, other = rest, other, mark
	}
}

// Some terminals leave sequences in a paste. It ends at its mark all the same, for the
// app and for the server: the app would take the mark for the end of the input as a part
// of the paste.
func TestStrangePastesEndLikeInTheApp(t *testing.T) {
	parts := []string{
		"\x1b[200~", "\x1b[200~", "\x1b[201~", "\x1b[201~", "\x1b", "[", "201~", "\x1b[A", "\x1bO", "A", "\x1b]", "\x1b]0;t",
		"\x1bP", "\x1b_G", "\x1b\\", "\a", "\x18", "x", "\r", "é", "\xc3", "\x9b", "\x90", "\x9c", ";1", "$",
	}
	mark := appEvents(t, inputEnd)[0]
	random := rand.New(rand.NewPCG(1, 2))
	pasting := map[bool]int{}
	for range 20000 {
		var input []string
		var in inputStream
		for range 1 + random.IntN(8) {
			input = append(input, parts[random.IntN(len(parts))])
			in.track([]byte(input[len(input)-1]))
		}
		if in.torn() {
			continue
		}
		pasting[in.inPaste()]++
		if want := openPaste(strings.Join(input, "")); in.inPaste() != want {
			t.Errorf("%q: pasting %v, want %v", input, in.inPaste(), want)
		}
		got := appEvents(t, append(input, inputEnd)...)
		if noticed := len(got) > 0 && reflect.DeepEqual(got[len(got)-1], mark); noticed == in.inPaste() {
			t.Errorf("%q: pasting %v, the app gets %#v", input, in.inPaste(), got)
		}
	}
	if pasting[true] < 1000 || pasting[false] < 1000 {
		t.Errorf("only checked %v", pasting)
	}
}
