package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/icex/termdesk/internal/terminal"
	"github.com/icex/termdesk/pkg/geometry"
)

// mouseProgram starts a program that tracks the mouse and shows its input.
func mouseProgram(t *testing.T, m Model, termID string, modes string) geometry.Rect {
	t.Helper()
	return startProgram(t, m, termID, modes, "cat")
}

// startProgram starts a program with this name that sets terminal modes and
// shows its input.
func startProgram(t *testing.T, m Model, termID, modes, name string) geometry.Rect {
	t.Helper()
	area := geometry.Rect{Width: m.width, Height: m.quakeFullHeight() - 1}
	if termID != quakeTermID {
		area = m.paneRectForTerm(m.windowForTerminal(termID), termID)
	}
	program := filepath.Join(t.TempDir(), name)
	script := "#!/bin/sh\nstty raw -echo; printf '\\033[?" + modes + "hready'; cat -v"
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	term, err := terminal.New(program, nil, area.Width, area.Height, 0, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { term.Close() })
	go term.ReadPtyLoop()
	m.terminals[termID] = term
	screenText(t, term, func(text string) bool { return text == "ready" })
	return area
}

// screenText returns the text on a screen, without spaces, once it is complete.
func screenText(t *testing.T, term *terminal.Terminal, complete func(string) bool) string {
	t.Helper()
	text := ""
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		if text = strings.Join(strings.Fields(term.CaptureFullBuffer(term.Height())), ""); complete(text) {
			return text
		}
	}
	t.Fatalf("the screen shows %q", text)
	return ""
}

// wantInput checks what a mouseProgram has received since the last call.
func wantInput(t *testing.T, m Model, termID, want string) {
	t.Helper()
	term := m.terminals[termID]
	calls := strings.Count(screenText(t, term, func(string) bool { return true }), ".")
	term.SendKey('.', 0, ".") // follows the mouse events
	text := screenText(t, term, func(text string) bool { return strings.Count(text, ".") > calls })
	got := strings.Split(strings.TrimPrefix(text, "ready"), ".")[calls]
	if got != want {
		t.Errorf("%s got %q, want %q", termID, got, want)
	}
}

func sgrMouse(button, x, y int, final string) string {
	return fmt.Sprintf("^[[<%d;%d;%d%s", button, x+1, y+1, final)
}

func TestMouseDragBelongsToTheProgram(t *testing.T) {
	for _, termID := range []string{"right", "pane", quakeTermID} {
		t.Run(termID, func(t *testing.T) {
			m := splitScrollableModel(t)
			if termID == quakeTermID {
				m = quakeModel(t)
			}
			area := mouseProgram(t, m, termID, "1002;1006")
			if termID == quakeTermID {
				m.quakeTerminal = m.terminals[quakeTermID]
				m = send(m, tea.KeyPressMsg(tea.Key{Code: '`', Mod: tea.ModCtrl}))
			}
			at := func(x, y int) tea.Mouse {
				return tea.Mouse{X: area.X + x, Y: area.Y + y, Button: tea.MouseLeft, Mod: tea.ModCtrl}
			}
			m = send(m,
				tea.MouseClickMsg(at(5, 3)),
				tea.MouseMotionMsg(at(6, 3)),
				tea.MouseMotionMsg(at(-1, area.Height+3)),
				tea.MouseReleaseMsg(at(area.Width, area.Height+3)),
			)
			wantInput(t, m, termID, sgrMouse(16, 5, 3, "M")+
				sgrMouse(48, 6, 3, "M")+
				sgrMouse(48, 0, area.Height-1, "M")+
				sgrMouse(16, area.Width-1, area.Height-1, "m"))
		})
	}
}

func TestMouseReleaseWithoutPress(t *testing.T) {
	m := scrollableModel(t)
	area := mouseProgram(t, m, "right", "1000;1006")
	inside := tea.Mouse{X: area.X + 5, Y: area.Y + 3, Button: tea.MouseLeft}
	title := tea.Mouse{X: area.X + 5, Y: area.Y - 1, Button: tea.MouseLeft}
	m = send(m, tea.MouseClickMsg(title), tea.MouseReleaseMsg(inside))
	wantInput(t, m, "right", "")
}

func TestMouseModifiers(t *testing.T) {
	m := scrollableModel(t)
	area := mouseProgram(t, m, "right", "1003;1006")
	mouse := tea.Mouse{X: area.X + 5, Y: area.Y + 3}
	want := ""
	for _, mod := range []struct {
		mod  tea.KeyMod
		bits int
	}{{0, 0}, {tea.ModAlt, 8}, {tea.ModCtrl, 16}, {tea.ModCtrl | tea.ModAlt, 24}} {
		mouse.Mod = mod.mod
		mouse.Button = tea.MouseWheelDown
		m = send(m, tea.MouseWheelMsg(mouse))
		mouse.Button = tea.MouseNone
		m = send(m, tea.MouseMotionMsg(mouse))
		mouse.Button = tea.MouseMiddle
		m = send(m, tea.MouseClickMsg(mouse), tea.MouseReleaseMsg(mouse))
		mouse.Button = tea.MouseRight
		m = send(m, tea.MouseClickMsg(mouse), tea.MouseReleaseMsg(mouse))
		want += sgrMouse(65+mod.bits, 5, 3, "M") + sgrMouse(35+mod.bits, 5, 3, "M") +
			sgrMouse(1+mod.bits, 5, 3, "M") + sgrMouse(1+mod.bits, 5, 3, "m") +
			sgrMouse(2+mod.bits, 5, 3, "M") + sgrMouse(2+mod.bits, 5, 3, "m")
	}
	wantInput(t, m, "right", want)
}

func TestRightClickGoesToThePaneUnderThePointer(t *testing.T) {
	m := splitScrollableModel(t)
	mouseProgram(t, m, "right", "1000;1006")
	area := mouseProgram(t, m, "pane", "1000;1006")
	left := m.paneRectForTerm(m.windowForTerminal("right"), "right")
	m = send(m,
		tea.MouseClickMsg(tea.Mouse{X: area.X + 2, Y: area.Y + 1, Button: tea.MouseRight}),
		tea.MouseReleaseMsg(tea.Mouse{X: area.X + 2, Y: area.Y + 1, Button: tea.MouseRight}))
	wantInput(t, m, "pane", sgrMouse(2, 2, 1, "M")+sgrMouse(2, 2, 1, "m"))
	m = send(m,
		tea.MouseClickMsg(tea.Mouse{X: left.X + 3, Y: left.Y + 2, Button: tea.MouseRight}),
		tea.MouseReleaseMsg(tea.Mouse{X: left.X + 3, Y: left.Y + 2, Button: tea.MouseRight}))
	wantInput(t, m, "right", sgrMouse(2, 3, 2, "M")+sgrMouse(2, 3, 2, "m"))
	wantLive(t, m, "right")
}

func TestHoverReachesTheQuakeTerminal(t *testing.T) {
	m := quakeModel(t)
	mouseProgram(t, m, quakeTermID, "1003;1006")
	mouseProgram(t, m, "right", "1003;1006")
	m.quakeTerminal = m.terminals[quakeTermID]
	m = send(m, tea.KeyPressMsg(tea.Key{Code: '`', Mod: tea.ModCtrl}))
	m = send(m, tea.MouseMotionMsg(tea.Mouse{X: 100, Y: 4}), tea.MouseMotionMsg(tea.Mouse{X: 100, Y: 25}))
	wantInput(t, m, quakeTermID, sgrMouse(35, 100, 4, "M"))
	wantInput(t, m, "right", "")
}

func TestMouseSelectionTakesWholeCharacters(t *testing.T) {
	for _, quake := range []bool{false, true} {
		m := quakeModel(t)
		termID, area := "right", m.wm.FocusedWindow().ContentRect()
		if quake {
			termID, area = quakeTermID, geometry.Rect{Width: m.width, Height: m.quakeFullHeight() - 1}
			m = send(m, tea.KeyPressMsg(tea.Key{Code: '`', Mod: tea.ModCtrl}))
		}
		m.terminals[termID].RestoreBuffer("你好世界 wide\nplain")
		for _, tt := range []struct {
			from, to int
			want     string
		}{{3, 4, "好世"}, {4, 3, "好世"}, {5, 0, "你好世"}, {9, 7, "界 w"}} {
			for _, shift := range []tea.KeyMod{0, tea.ModShift} {
				from := tea.Mouse{X: area.X + tt.from, Y: area.Y, Button: tea.MouseLeft, Mod: shift}
				to := tea.Mouse{X: area.X + tt.to, Y: area.Y, Button: tea.MouseLeft, Mod: shift}
				m = send(m, tea.MouseClickMsg(from), tea.MouseMotionMsg(to), tea.MouseReleaseMsg(to))
				m = send(m, keyPress('y'))
				if got := m.clipboard.Paste(); got != tt.want {
					t.Errorf("quake %v: columns %d to %d: copied %q, want %q", quake, tt.from, tt.to, got, tt.want)
				}
			}
		}
	}
}
