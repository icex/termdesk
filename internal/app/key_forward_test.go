package app

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/icex/termdesk/internal/window"
	"github.com/icex/termdesk/pkg/geometry"
)

func TestHomeAndEndReachPrograms(t *testing.T) {
	press := func(code rune, mod tea.KeyMod) tea.Msg { return tea.KeyPressMsg(tea.Key{Code: code, Mod: mod}) }
	keys := []tea.Msg{
		press(tea.KeyHome, 0), press(tea.KeyEnd, 0), press(tea.KeyKpHome, tea.ModNumLock),
		press(tea.KeyHome, tea.ModCtrl), press(tea.KeyEnd, tea.ModShift),
	}
	const modified = "^[[1;5H^[[1;2F"
	for _, tt := range []struct{ name, modes, want string }{
		{"editor", "25", "^[[H^[[F^[[H"},
		{"editor", "1", "^[OH^[OF^[OH"}, // application cursor keys
		{"fish", "1", "^[OH^[OF^[OH"},
		{"zsh", "25", "^[OH^[OF^[OH"},
		{"bash", "25", "^[[1~^[[4~^[[1~"},
		{"sh", "25", "^A^E^A"},
	} {
		for _, termID := range []string{"right", quakeTermID} {
			t.Run(tt.name+" "+tt.modes+" "+termID, func(t *testing.T) {
				m := quakeModel(t)
				startProgram(t, m, termID, tt.modes, tt.name)
				if termID == quakeTermID {
					m.quakeTerminal = m.terminals[quakeTermID]
					m = send(m, press('`', tea.ModCtrl))
				}
				m = send(m, keys...)
				wantInput(t, m, termID, tt.want+modified)
			})
		}
	}
}

func TestSyncedPanesGetEveryKeyOnce(t *testing.T) {
	m := splitScrollableModel(t)
	hidden := window.NewWindow("hidden", "hidden", geometry.Rect{X: 0, Y: 1, Width: 60, Height: 30}, nil)
	hidden.Minimized = true
	m.wm.AddWindow(hidden)
	m.wm.FocusWindow("right")
	for _, termID := range []string{"left", "right", "pane", "hidden"} {
		startProgram(t, m, termID, "25", "zsh")
	}
	m = send(m, keyPress(',')) // before the panes are synced
	m.syncPanes = true
	m = send(m, keyPress('x'), tea.KeyPressMsg(tea.Key{Code: tea.KeyHome}))
	wantInput(t, m, "pane", ",x^[OH")
	wantInput(t, m, "left", "x^[OH")
	wantInput(t, m, "right", "x^[OH")
	wantInput(t, m, "hidden", "")
}
