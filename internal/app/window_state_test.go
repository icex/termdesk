package app

import (
	"os"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/icex/termdesk/internal/workspace"
)

// A window has the title of its program only as long as the program runs.
func TestWindowTitleAfterProgramEnds(t *testing.T) {
	t.Setenv("USER", "someone")
	host, _ := os.Hostname()
	m := setupReadyModel()
	m.openTerminalWindowWith("/bin/cat", nil, "My shell", "")
	w := m.wm.FocusedWindow()
	term := m.terminals[w.ID]
	defer term.Close()

	title := func(osc, want string) {
		t.Helper()
		term.RestoreBuffer("\x1b]2;" + osc + "\x07")
		m.updateDockRunning()
		if w.Title != want {
			t.Errorf("after title %q: %q, want %q", osc, w.Title, want)
		}
	}
	title("vim main.go", "vim main.go")
	title("", "My shell")
	title("htop", "htop")
	title("someone@"+host+": ~", "My shell")
	w.Title, w.TitleLocked = "renamed", true
	title("vim", "renamed")
}

func TestWindowTitlesInWorkspace(t *testing.T) {
	m := setupReadyModel()
	m.openTerminalWindowWith("/bin/cat", nil, "My shell", "")
	m.openTerminalWindowWith("/bin/cat", nil, "My logs", "")
	windows := m.wm.Windows()
	windows[0].Title = "vim main.go"
	windows[1].Title, windows[1].TitleLocked = "renamed", true

	dir := t.TempDir()
	if err := workspace.SaveWorkspace(m.captureWorkspaceState(), dir); err != nil {
		t.Fatal(err)
	}
	state, err := workspace.LoadWorkspace(dir)
	if err != nil {
		t.Fatal(err)
	}
	if w := state.Windows[0]; w.Title != "vim main.go" || w.DefaultTitle != "My shell" || w.TitleLocked {
		t.Errorf("window = %+v", w)
	}
	if w := state.Windows[1]; w.Title != "renamed" || !w.TitleLocked {
		t.Errorf("renamed window = %+v", w)
	}
}

// The dock shows what a key has done at once, not only after the next message.
func TestDockIsUpToDate(t *testing.T) {
	m := setupDesktop(t) // without animations, which would send messages
	openEchos(t, &m, "ant", "bee", "cat", "dog")
	m = send(m, CursorBlinkMsg{})
	drawn := func() string {
		frame := screen(m)
		return frame[strings.LastIndex(frame, "\n")+1:]
	}
	for name, keys := range map[string][]tea.Key{
		"minimize": {letter('m')},
		"close":    {letter('w'), letter('y')},
		"focus":    {letter('1')},
	} {
		before := drawn()
		m = prefixed(m, keys[0])
		for _, key := range keys[1:] {
			m = send(m, tea.KeyPressMsg(key))
		}
		now := drawn()
		m = send(m, CursorBlinkMsg{})
		if later := drawn(); now == before || now != later {
			t.Errorf("%s: the dock was\n%s\nis\n%s\nand later\n%s", name, normalizeViewText(before), normalizeViewText(now), normalizeViewText(later))
		}
	}
}

func TestTerminalModeNeedsTerminal(t *testing.T) {
	m := setupReadyModel()
	m.openTerminalWindowWith("/bin/cat", nil, "cat", "")
	w := m.wm.FocusedWindow()
	m.inputMode = ModeTerminal
	if m = send(m, CursorBlinkMsg{}); m.inputMode != ModeTerminal {
		t.Fatalf("mode with a terminal = %v", m.inputMode)
	}
	m.closeTerminal(w.ID)
	m.wm.RemoveWindow(w.ID)
	if m = send(m, CursorBlinkMsg{}); m.inputMode != ModeNormal {
		t.Errorf("mode without windows = %v", m.inputMode)
	}
}
