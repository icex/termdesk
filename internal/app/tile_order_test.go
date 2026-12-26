package app

import (
	"cmp"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/icex/termdesk/internal/window"
	"github.com/icex/termdesk/internal/workspace"
	"github.com/icex/termdesk/pkg/geometry"
)

// tiles returns the titles of the windows from the top left to the bottom right.
func tiles(m Model) string {
	windows := slices.Clone(m.wm.VisibleWindows())
	slices.SortFunc(windows, func(a, b *window.Window) int {
		return cmp.Or(cmp.Compare(a.Rect.Y, b.Rect.Y), cmp.Compare(a.Rect.X, b.Rect.X))
	})
	var titles []string
	for _, w := range windows {
		titles = append(titles, w.Title)
	}
	return strings.Join(titles, " ")
}

// tiledDesk returns a desktop in tiling mode with ant, bee and cat, bee being focused.
func tiledDesk(t *testing.T, layout string) Model {
	m := setupDesktop(t)
	openWindows(&m, "ant", "bee", "cat")
	m.wm.FocusWindow(m.wm.InOrder()[1].ID)
	m.tilingMode, m.tilingLayout = true, layout
	m.applyTilingLayout()
	return completeAnimations(m)
}

func openTile(t *testing.T, m *Model, title string) {
	m.createTerminalWindow(TerminalWindowOpts{Command: "/bin/cat", DisplayName: title})
	term := m.terminals[m.wm.FocusedWindow().ID]
	t.Cleanup(func() { term.Close() })
	*m = completeAnimations(*m)
}

func TestTilesAreInTheOrderOfTheDock(t *testing.T) {
	for _, layout := range []string{"columns", "rows", "all"} {
		m := tiledDesk(t, layout)
		check := func(when, want string) {
			t.Helper()
			if got, dock := tiles(m), strings.Join(dockTitles(&m), " "); got != want || dock != want {
				t.Errorf("%s: %s the tiles are %s and the dock has %s, want %s", layout, when, got, dock, want)
			}
		}
		check("at first", "ant bee cat")
		openTile(t, &m, "dog")
		check("after a new window", "ant bee cat dog")
		m.minimizeWindow(m.wm.InOrder()[1])
		m = completeAnimations(m)
		if got := tiles(m); got != "ant cat dog" {
			t.Errorf("%s: without bee the tiles are %s", layout, got)
		}
		m.restoreMinimizedWindow(m.wm.InOrder()[1])
		m = completeAnimations(m)
		check("after bee is back", "ant bee cat dog")
	}
}

func TestSwappedTilesStaySwapped(t *testing.T) {
	m := tiledDesk(t, "columns")
	m = completeAnimations(pressKeys(m, tea.Key{Code: 'a', Mod: tea.ModCtrl}, tea.Key{Code: 'h', Mod: tea.ModAlt}))
	if got := tiles(m); got != "bee ant cat" {
		t.Fatalf("the swap gives %s", got)
	}
	openTile(t, &m, "dog")
	m = completeAnimations(send(m, tea.WindowSizeMsg{Width: 150, Height: 45}))
	if got, dock := tiles(m), strings.Join(dockTitles(&m), " "); got != "bee ant cat dog" || dock != got {
		t.Errorf("later the tiles are %s and the dock has %s", got, dock)
	}
}

func TestSwapWithoutTilingLeavesTheDock(t *testing.T) {
	m := tiledDesk(t, "columns")
	m.tilingMode = false
	m = completeAnimations(m.swapFocusedWindow(swapLeft))
	if got, dock := tiles(m), strings.Join(dockTitles(&m), " "); got != "bee ant cat" || dock != "ant bee cat" {
		t.Errorf("the windows are %s and the dock has %s", got, dock)
	}
}

// The user could not give a window of a fixed size its size back.
// A workspace comes back on a screen of another size: from its file, or from the background.
func TestTilesFitTheScreenWhenTheyComeBack(t *testing.T) {
	for _, layout := range []string{"columns", "rows", "all"} {
		for _, from := range []string{"file", "background"} {
			t.Run(layout+", from the "+from, func(t *testing.T) {
				d := newLiveDesk(t)
				home := d.inWorkspace()
				d.m = resizeTo(d.m, 200, 50)
				d.m.tilingMode, d.m.tilingLayout = true, layout
				for _, title := range []string{"ant", "bee", "cat", "dog", "eel"} {
					d.m.createTerminalWindow(TerminalWindowOpts{Command: "/bin/cat", DisplayName: title})
				}
				d.m = completeAnimations(d.m)
				before := tiles(d.m)
				if from == "file" {
					if err := workspace.SaveWorkspace(d.m.captureWorkspaceState(), home); err != nil {
						t.Fatal(err)
					}
					d.m.closeAllTerminals()
					program := d.m.progRef
					d.m = resizeTo(setupReadyModel(), 100, 30)
					d.m.progRef = program
					d.m.tilingMode, d.m.tilingLayout = true, layout
					state, err := workspace.LoadWorkspace(home)
					if err != nil || !d.m.restoreWorkspace(state, home) {
						t.Fatalf("the workspace does not come back: %v", err)
					}
				} else {
					d.switchTo(t.TempDir())
					d.m = resizeTo(d.m, 100, 30)
					d.switchTo(home)
				}
				d.m = completeAnimations(d.m)
				checkTiles(t, d.m, "back")
				if got := tiles(d.m); got != before {
					t.Errorf("the tiles are %s, before %s", got, before)
				}
				for _, w := range d.m.wm.Windows() {
					if term, cr := d.m.terminals[w.ID], w.ContentRect(); term.Width() != cr.Width || term.Height() != cr.Height {
						t.Errorf("%s has %dx%d cells, its window %dx%d", w.Title, term.Width(), term.Height(), cr.Width, cr.Height)
					}
				}
			})
		}
	}
}

func TestSwapLeavesWindowsOfFixedSize(t *testing.T) {
	m := tiledDesk(t, "columns")
	cat := m.wm.InOrder()[2].Rect
	place := geometry.Rect{X: cat.X - 10, Y: 5, Width: 30, Height: 10} // between bee and cat
	calc := window.NewWindow("calc", "calc", place, nil)
	calc.Resizable = false
	m.wm.AddWindow(calc)

	m.wm.FocusWindow(m.wm.InOrder()[1].ID)
	m = completeAnimations(m.swapFocusedWindow(swapRight))
	if got := tiles(m); got != "ant cat bee calc" || calc.Rect != place {
		t.Errorf("from bee to the right: %s, calc at %v", got, calc.Rect)
	}
	m.wm.FocusWindow(calc.ID)
	m = completeAnimations(m.swapFocusedWindow(swapLeft))
	if got := tiles(m); got != "ant cat bee calc" || calc.Rect != place {
		t.Errorf("from calc to the left: %s, calc at %v", got, calc.Rect)
	}
}

func TestSwapWithAMaximizedWindow(t *testing.T) {
	m := setupDesktop(t)
	openWindows(&m, "ant", "bee")
	ant, bee := m.wm.InOrder()[0], m.wm.InOrder()[1]
	place := ant.Rect
	m.wm.FocusWindow(bee.ID)
	window.Maximize(bee, m.wm.WorkArea())

	m = completeAnimations(m.swapFocusedWindow(swapLeft))
	m = completeAnimations(send(m, tea.WindowSizeMsg{Width: 170, Height: 50}))
	if bee.Rect != place || bee.IsMaximized() {
		t.Errorf("bee is at %v, maximized: %v, want the place of ant, %v", bee.Rect, bee.IsMaximized(), place)
	}
	if ant.Rect != m.wm.WorkArea() || !ant.IsMaximized() {
		t.Errorf("ant is at %v, maximized: %v, want the whole work area", ant.Rect, ant.IsMaximized())
	}
}

func TestTileSpawnPlacesTheNewTile(t *testing.T) {
	for _, tt := range []struct{ preset, layout, want string }{
		{"auto", "columns", "ant bee cat dog"},
		{"left", "columns", "ant dog bee cat"},
		{"right", "columns", "ant bee dog cat"},
		{"up", "rows", "ant dog bee cat"},
		{"down", "rows", "ant bee dog cat"},
	} {
		m := tiledDesk(t, tt.layout)
		m.tileSpawnPreset = tt.preset
		openTile(t, &m, "dog")
		if got, dock := tiles(m), strings.Join(dockTitles(&m), " "); got != tt.want || dock != tt.want {
			t.Errorf("%s: the tiles are %s and the dock has %s, want %s", tt.preset, got, dock, tt.want)
		}
		if got := focusedTitle(m); got != "dog" {
			t.Errorf("%s: the focus is at %s", tt.preset, got)
		}
	}
}

func TestTabFollowsTheDock(t *testing.T) {
	for _, tt := range []struct {
		key  tea.Key
		want string
	}{
		{tea.Key{Code: tea.KeyTab}, "cat ant bee"},
		{tea.Key{Code: tea.KeyTab, Mod: tea.ModShift}, "ant cat bee"},
	} {
		m := setupDesktop(t)
		openWindows(&m, "ant", "bee", "cat")
		m.wm.FocusWindow(m.wm.InOrder()[1].ID)
		var got []string
		for range 3 {
			m = pressKeys(m, tt.key)
			got = append(got, focusedTitle(m))
		}
		if got := strings.Join(got, " "); got != tt.want {
			t.Errorf("%v goes to %s, want %s", tt.key, got, tt.want)
		}
	}
}

func TestCascadeShowsAllTitles(t *testing.T) {
	for front := range 3 {
		m := setupDesktop(t)
		openWindows(&m, "ant", "bee", "cat")
		m.wm.FocusWindow(m.wm.InOrder()[front].ID)
		m.animateCascade()
		m = completeAnimations(m)
		windows := m.wm.Windows()
		for i, w := range windows {
			for _, above := range windows[i+1:] {
				if above.Rect.Contains(geometry.Point{X: w.Rect.X, Y: w.Rect.Y}) {
					t.Errorf("%s covers the title of %s", above.Title, w.Title)
				}
			}
		}
	}
}
