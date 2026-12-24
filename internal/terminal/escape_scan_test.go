package terminal

import (
	"io"
	"strings"
	"testing"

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
