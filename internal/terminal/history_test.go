package terminal

import (
	"reflect"
	"strings"
	"testing"
)

// print shows text the way a program would.
func print(tr *Terminal, text string) {
	tr.safeEmuWrite([]byte(strings.ReplaceAll(text, "\n", "\r\n")))
}

func TestSavedTextRestoresTheSameHistory(t *testing.T) {
	const text = "你好世界 ok\ncafe\u0301 👍🏽!\n\n  indented\nplain\nvisible 你好\nlast"
	tr := newScriptedTerminal(t, &scriptedPty{open: true}, 30, 3)
	print(tr, text)
	if got := tr.CaptureFullBuffer(100); got != text {
		t.Fatalf("saved %q, want %q", got, text)
	}
	restored := newScriptedTerminal(t, &scriptedPty{open: true}, 30, 3)
	restored.RestoreBuffer(text)
	if got := restored.CaptureFullBuffer(100); got != text {
		t.Errorf("restored %q, want %q", got, text)
	}
	if got, want := restored.ScrollbackLen(), tr.ScrollbackLen(); got != want {
		t.Fatalf("restored history has %d lines, want %d", got, want)
	}
	for i := range tr.ScrollbackLen() {
		if got, want := restored.ScrollbackLine(i), tr.ScrollbackLine(i); !reflect.DeepEqual(got, want) {
			t.Errorf("history line %d is\n%v, want\n%v", i, got, want)
		}
	}
}

func TestRestoreIntoNarrowerWindowKeepsAllText(t *testing.T) {
	text := strings.Repeat("a", 25) + "\n" + strings.Repeat("b", 25) + "\n" + strings.Repeat("c", 25)
	tr := newScriptedTerminal(t, &scriptedPty{open: true}, 10, 3)
	tr.RestoreBuffer(text)
	got := strings.ReplaceAll(tr.CaptureFullBuffer(100), "\n", "")
	if want := strings.ReplaceAll(text, "\n", ""); got != want {
		t.Errorf("restored %q, want %q", got, want)
	}
}
