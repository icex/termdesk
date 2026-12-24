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
