package terminal

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/cvt"
)

// childlessTerminal has a real emulator but no child; output is fed to
// safeEmuWrite, one call per PTY read.
func childlessTerminal(t *testing.T, cols, rows int) *Terminal {
	t.Helper()
	term := NewWithDeps(&mockPty{reader: strings.NewReader(""), writer: io.Discard}, cvt.NewSafeEmulator(cols, rows), cols, rows)
	t.Cleanup(func() { term.Close() })
	return term
}

func TestTitleAtEveryReadBoundary(t *testing.T) {
	// U+2733 is E2 9C B3 in UTF-8; a lone 9C would end the title.
	const title = "✳ Fixing tests"
	for _, end := range []string{"\x07", "\x1b\\", "\x9c"} {
		seq := "before\x1b]0;" + title + end + "after"
		for split := 1; split < len(seq); split++ {
			term := childlessTerminal(t, 40, 3)
			term.safeEmuWrite([]byte(seq[:split]))
			term.safeEmuWrite([]byte(seq[split:]))
			if term.Title() != title || strings.TrimSpace(term.CaptureBufferText()) != "beforeafter" {
				t.Fatalf("terminator %q split %d: title %q, screen %q", end, split, term.Title(), term.CaptureBufferText())
			}
		}
	}
}

func TestTitleComesBackAfterFullScreenProgram(t *testing.T) {
	term := childlessTerminal(t, 40, 3)
	term.safeEmuWrite([]byte("\x1b]2;shell\x07"))
	// smcup and rmcup of xterm-256color save and restore the title.
	term.safeEmuWrite([]byte("\x1b[?1049h\x1b[22;0;0t\x1b]2;vim\x07"))
	if term.Title() != "vim" {
		t.Fatalf("title in vim: %q", term.Title())
	}
	term.safeEmuWrite([]byte("\x1b[?1049l\x1b[23;0;0t"))
	if term.Title() != "shell" {
		t.Fatalf("title after vim: %q, want %q", term.Title(), "shell")
	}
}

// screenText joins the non-empty rows of the screen with "|".
func screenText(term *Terminal) string {
	var rows []string
	for _, row := range strings.Split(term.CaptureBufferText(), "\n") {
		if row = strings.TrimRight(row, " "); row != "" {
			rows = append(rows, row)
		}
	}
	return strings.Join(rows, "|")
}

func TestCharactersEndingIn0x90AreNotSixel(t *testing.T) {
	// The last UTF-8 byte of all these characters is 90, the 8-bit DCS.
	for _, text := range []string{"←q quit", "═q", "▐0;1q bar", "Аq", "x 😐q"} {
		stream := text + "\r\nnext line"
		for split := 0; split < len(stream); split++ {
			term := childlessTerminal(t, 40, 4)
			images := 0
			term.SetOnImageGraphics(func([]byte, ImageFormat, int) int { images++; return 0 })
			term.safeEmuWrite([]byte(stream[:split]))
			term.safeEmuWrite([]byte(stream[split:]))
			if got := strings.ReplaceAll(screenText(term), "😐 ", "😐"); got != text+"|next line" || images != 0 {
				t.Fatalf("%q split %d: screen %q, %d images", text, split, got, images)
			}
		}
	}
}

func TestCharactersContaining0x9CDoNotEndSixel(t *testing.T) {
	const stream = "\x1bPq~~✳~“~\x1b\\after"
	for split := 0; split < len(stream); split++ {
		term := childlessTerminal(t, 40, 4)
		var images []string
		term.SetOnImageGraphics(func(raw []byte, _ ImageFormat, _ int) int {
			images = append(images, string(raw))
			return 0
		})
		term.safeEmuWrite([]byte(stream[:split]))
		term.safeEmuWrite([]byte(stream[split:]))
		if len(images) != 1 || images[0] != strings.TrimSuffix(stream, "after") || screenText(term) != "after" {
			t.Fatalf("split %d: images %q, screen %q", split, images, screenText(term))
		}
	}
}

// scanOutput feeds reads to a fresh terminal and describes what came of them:
// the intercepted sequences in order, then the screen.
func scanOutput(t *testing.T, reads ...string) string {
	t.Helper()
	term := childlessTerminal(t, 40, 6)
	var events []string
	term.SetOnKittyGraphics(func(cmd *KittyCommand, _ []byte) *PlacementResult {
		events = append(events, fmt.Sprintf("kitty %c %s, ", cmd.Action, cmd.Data))
		return nil
	})
	term.SetOnImageGraphics(func(raw []byte, _ ImageFormat, _ int) int {
		events = append(events, fmt.Sprintf("image %q, ", raw))
		return 0
	})
	term.SetOnClipboard(func(text string) { events = append(events, "copy "+text+", ") })
	for _, read := range reads {
		term.safeEmuWrite([]byte(read))
	}
	if term.AppState() != "" {
		events = append(events, "state "+term.AppState()+", ")
	}
	return strings.Join(events, "") + screenText(term)
}

func TestInterceptedSequencesAtEveryReadBoundary(t *testing.T) {
	for _, tc := range []struct{ seq, want string }{
		{"\x1b_Ga=t,f=100,i=7;aGVsbG8=\x1b\\", "kitty t hello, abcd"},
		{"\x1bP0;1q#0~~-~~\x1b\\", `image "\x1bP0;1q#0~~-~~\x1b\\", ab|cd`},
		{"\x900;1q#0~~-~~\x9c", `image "\x900;1q#0~~-~~\x9c", ab|cd`},
		{"\x1b]1337;File=inline=1:aGVsbG8=\x07", `image "\x1b]1337;File=inline=1:aGVsbG8=\a", ab|cd`},
		{"\x1b]1337;File=inline=1:aGVsbG8=\x1b\\", `image "\x1b]1337;File=inline=1:aGVsbG8=\x1b\\", ab|cd`},
		// imgcat sends images in parts. Not all terminals know that, so they get them whole.
		{"\x1b]1337;MultipartFile=inline=1;size=5\x07\x1b]1337;FilePart=aGVs\x07\x1b]1337;FilePart=bG8=\x1b\\\x1b]1337;FileEnd\x07",
			`image "\x1b]1337;File=inline=1;size=5:aGVsbG8=\a", ab|cd`},
		{"\x1b]1337;FilePart=aGVs\x07\x1b]1337;FileEnd\x07", "abcd"},
		// A file that is not shown takes no space.
		{"\x1b]1337;File=name=eA==;size=5:aGVsbG8=\x07", `image "\x1b]1337;File=name=eA==;size=5:aGVsbG8=\a", abcd`},
		{"\x1b]1337;File=inline=0:aGVsbG8=\x07", `image "\x1b]1337;File=inline=0:aGVsbG8=\a", abcd`},
		{"\x1b]1337;SetMark\x07", "abcd"},
		{"\x1b]667;state-response;e30=\x07", "state e30=, abcd"},
		{"\x1b]52;c;aGVsbG8=\x07", "copy hello, abcd"},
		{"\x1b]1337;CursorShape=1\x07", "abcd"},
		{"\x1b[38;2;1;2;3m", "abcd"},
	} {
		stream := "ab" + tc.seq + "cd"
		if got := scanOutput(t, stream); got != tc.want {
			t.Errorf("%q in one read:\n got %s\nwant %s", tc.seq, got, tc.want)
		}
		if got := scanOutput(t, strings.Split(stream, "")...); got != tc.want {
			t.Errorf("%q byte by byte:\n got %s\nwant %s", tc.seq, got, tc.want)
		}
		for split := 1; split < len(stream); split++ {
			if got := scanOutput(t, stream[:split], stream[split:]); got != tc.want {
				t.Errorf("%q split at %d:\n got %s\nwant %s", tc.seq, split, got, tc.want)
			}
		}
	}
}

func TestTextBeforeUnfinishedSequenceIsShownAtOnce(t *testing.T) {
	for _, tail := range []string{"\x1b", "\x1b]", "\x1b]1337;Fi", "\x1b_", "\x1bP", "\xe2\x86"} {
		term := childlessTerminal(t, 40, 3)
		term.safeEmuWrite([]byte("prompt" + tail))
		if screenText(term) != "prompt" {
			t.Errorf("output ending in %q: screen %q", tail, screenText(term))
		}
	}
	term := childlessTerminal(t, 40, 3)
	for _, read := range []string{"one\x1b", "[31mtwo\x1b", "\x1b[0mthree"} {
		term.safeEmuWrite([]byte(read))
	}
	if screenText(term) != "onetwothree" {
		t.Errorf("after a held ESC: screen %q", screenText(term))
	}
}

func TestSeveralImagesInOneRead(t *testing.T) {
	images := []struct{ kind, seq string }{
		{"kitty", "\x1b_Ga=t,i=7;aGVsbG8=\x1b\\"},
		{"sixel", "\x1bPq~~\x1b\\"},
		{"iterm2", "\x1b]1337;File=inline=1:aGVsbG8=\x07"},
	}
	for n := range 27 {
		order := []int{n / 9, n / 3 % 3, n % 3}
		term := childlessTerminal(t, 40, 6)
		var got []string
		// Each image is logged with the text that was on the screen when it came.
		log := func(kind string) {
			got = append(got, strings.ReplaceAll(screenText(term), "|", "")+" "+kind)
		}
		term.SetOnKittyGraphics(func(*KittyCommand, []byte) *PlacementResult { log("kitty"); return nil })
		term.SetOnImageGraphics(func(_ []byte, format ImageFormat, _ int) int {
			log(map[ImageFormat]string{ImageFormatSixel: "sixel", ImageFormatIterm2: "iterm2"}[format])
			return 0
		})
		stream, text := "", ""
		var want []string
		for i, image := range order {
			text += string(rune('a' + i))
			stream += string(rune('a'+i)) + images[image].seq
			want = append(want, text+" "+images[image].kind)
		}
		term.safeEmuWrite([]byte(stream + "end"))
		log("end")
		want = append(want, text+"end end")
		if strings.Join(got, ", ") != strings.Join(want, ", ") {
			t.Errorf("got  %q\nwant %q", got, want)
		}
	}
}

func TestScreenClearAtEveryReadBoundary(t *testing.T) {
	for _, seq := range []string{"\x1b[H\x1b[2J", "\x1b[3J", "\x1bc"} {
		stream := "ab" + seq + "cd"
		for split := 1; split < len(stream); split++ {
			term := childlessTerminal(t, 40, 4)
			clears := 0
			term.SetOnScreenClear(func(alt bool) {
				if !alt {
					clears++
				}
			})
			term.safeEmuWrite([]byte(stream[:split]))
			term.safeEmuWrite([]byte(stream[split:]))
			if clears != 1 {
				t.Errorf("%q split at %d: %d clears reported", seq, split, clears)
			}
		}
	}
}

func TestScreenClearIsReportedOnItsScreen(t *testing.T) {
	term := childlessTerminal(t, 40, 4)
	var alt []bool
	term.SetOnScreenClear(func(onAlt bool) { alt = append(alt, onAlt) })
	for _, tc := range []struct {
		name, data string
		want       []bool
	}{
		{"shell", "\x1b[2J", []bool{false}},
		{"program that starts and exits", "\x1b[?1049h\x1b[2Jtext\x1b[?1049l", []bool{true}},
		{"both", "\x1b[2J\x1b[?1049h\x1b[2Jtext\x1b[?1049l", []bool{false, true}},
		{"reset", "\x1bc", []bool{false, true}},
		{"other erases", "\x1b[J\x1b[1J\x1b[?2J\x1b[2K", nil},
	} {
		alt = nil
		term.safeEmuWrite([]byte(tc.data))
		if !slices.Equal(alt, tc.want) {
			t.Errorf("%s: cleared alternate screen = %v, want %v", tc.name, alt, tc.want)
		}
	}
}

// replies passes on what the terminal sends to its child.
type replies chan string

func (r replies) Write(data []byte) (int, error) {
	r <- string(data)
	return len(data), nil
}

func TestWindowSizeQueryAtEveryReadBoundary(t *testing.T) {
	for query, want := range map[string]string{
		"\x1b[14t": "\x1b[4;432;720t",
		"\x1b[16t": "\x1b[6;18;9t",
		"\x1b[18t": "\x1b[8;24;80t",
	} {
		for split := 1; split < len(query); split++ {
			toChild := make(replies, 8)
			term := NewWithDeps(&mockPty{reader: strings.NewReader(""), writer: toChild}, cvt.NewSafeEmulator(80, 24), 80, 24)
			term.SetCellPixelSize(9, 18)
			term.safeEmuWrite([]byte(query[:split]))
			term.safeEmuWrite([]byte(query[split:]))
			select {
			case got := <-toChild:
				if got != want {
					t.Errorf("%q split at %d: reply %q, want %q", query, split, got, want)
				}
			case <-time.After(10 * time.Second):
				t.Errorf("%q split at %d: no reply", query, split)
			}
			term.Close()
		}
	}
}

func TestChildLearnsCellSize(t *testing.T) {
	// The pause makes the query arrive in two reads.
	script := `stty raw -echo; printf '\033['; sleep 0.3; printf '16t'; dd bs=1 count=9 2>/dev/null | tr '\033' E; sleep 60`
	term, err := New("/bin/sh", []string{"-c", script}, 80, 24, 9, 18, "")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer term.Close()
	go func() {
		buf := make([]byte, 4096)
		for {
			if _, err := term.ReadOnce(buf); err != nil {
				return
			}
		}
	}()
	for deadline := time.Now().Add(10 * time.Second); screenText(term) != "E[6;18;9t"; {
		if time.Now().After(deadline) {
			t.Fatalf("screen shows %q", screenText(term))
		}
		time.Sleep(10 * time.Millisecond)
	}
}
