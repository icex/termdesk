package app

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/icex/termdesk/internal/terminal"
	"github.com/icex/termdesk/internal/window"
	"github.com/icex/termdesk/pkg/geometry"
)

// smallDesk returns a desktop of this size with n windows. Their tiles are in
// another order than the windows lie on each other.
func smallDesk(t *testing.T, width, height, n int) Model {
	t.Helper()
	withTestConfig(t) // choosing a layout saves it
	m := setupReadyModel()
	m.animationsOn = false
	m = resizeTo(m, width, height)
	for i := range n {
		tile := 2*i + 1
		if tile >= n {
			tile = 2 * (i - n/2)
		}
		id := fmt.Sprintf("w%d", tile)
		w := window.NewWindow(id, id, geometry.Rect{X: i, Y: 1 + i, Width: 60, Height: 12}, nil)
		w.Order = tile + 1
		m.wm.AddWindow(w)
	}
	return m
}

// startNamed starts a program in each window that shows the name of the window.
func startNamed(t *testing.T, m *Model) {
	t.Helper()
	for _, w := range m.wm.Windows() {
		cr := w.ContentRect()
		term, err := terminal.New("/bin/sh", []string{"-c", `printf "program-$0"; exec cat`, w.ID}, cr.Width, cr.Height, 0, 0, "")
		if err != nil {
			t.Fatal(err)
		}
		m.terminals[w.ID] = term
		run(t, term)
		waitForText(t, term, "program-"+w.ID)
	}
}

// checkTiles checks that windows are big enough, that each of them can be seen, and
// that nothing covers the focused one.
func checkTiles(t *testing.T, m Model, when string) {
	t.Helper()
	free := make(map[*window.Window]int) // cells
	for y := range m.height {
		for x := range m.width {
			free[m.wm.WindowAt(geometry.Point{X: x, Y: y})]++
		}
	}
	for _, w := range m.wm.VisibleWindows() {
		if w.ContentRect().IsEmpty() || w.Rect.Width < 20 {
			t.Errorf("%s: %s at %v is too small", when, w.ID, w.Rect)
		}
		if free[w] == 0 {
			t.Errorf("%s: %s at %v cannot be seen", when, w.ID, w.Rect)
		}
		if w.Focused && free[w] != w.Rect.Width*w.Rect.Height {
			t.Errorf("%s: %s at %v has the focus and is covered", when, w.ID, w.Rect)
		}
	}
	if m.wm.FocusedWindow() == nil {
		t.Errorf("%s: no window has the focus", when)
	}
}

func TestTileMoreWindowsThanFit(t *testing.T) {
	tests := []struct {
		action        string
		width, height int
	}{
		{"tile_rows", 80, 24},
		{"tile_columns", 80, 24},
		{"tile_all", 60, 9},
	}
	for _, tt := range tests {
		for _, animations := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, animations %v", tt.action, animations), func(t *testing.T) {
				m := smallDesk(t, tt.width, tt.height, 10)
				startNamed(t, &m)
				m.animationsOn = animations
				m = windowAction(m, tt.action)
				m.View()
				m = completeAnimations(m)
				checkTiles(t, m, tt.action)
				frame := screen(m)
				for _, w := range m.wm.Windows() {
					cr, term := w.ContentRect(), m.terminals[w.ID]
					if term.Width() != cr.Width || term.Height() != cr.Height {
						t.Errorf("the terminal of %s has %dx%d cells, its window %dx%d", w.ID, term.Width(), term.Height(), cr.Width, cr.Height)
					}
					if tt.action == "tile_rows" && !strings.Contains(frame, "program-"+w.ID) {
						t.Errorf("the program of %s cannot be seen", w.ID)
					}
				}
				if t.Failed() {
					t.Log("\n" + normalizeViewText(frame))
				}
			})
		}
	}
}

func TestSnapOnTinyScreen(t *testing.T) {
	for _, action := range []string{"snap_left", "snap_right", "snap_top", "snap_bottom"} {
		m := smallDesk(t, 20, 5, 1)
		startNamed(t, &m)
		m = windowAction(m, action)
		checkTiles(t, m, action)
		if frame := screen(m); !strings.Contains(frame, "program-w0") {
			t.Errorf("%s: the program cannot be seen:\n%s", action, normalizeViewText(frame))
		}
	}
}

// Whatever gives a tile the focus, it lies above the tiles that overlap it.
func TestFocusedTileIsNotCovered(t *testing.T) {
	open := func(preset string) func(Model) Model {
		return func(m Model) Model {
			m.tileSpawnPreset = preset
			m.openTerminalWindowWith("/bin/cat", nil, "", "")
			return m
		}
	}
	restore := func(m Model) Model {
		for _, w := range slices.Clone(m.wm.Windows()) {
			m.restoreMinimizedWindow(w)
		}
		return m
	}
	minimize := func(id string) func(Model) Model {
		return func(m Model) Model { m.minimizeWindow(m.wm.WindowByID(id)); return m }
	}
	steps := []windowStep{
		{"tiling mode", func(m Model) Model { return windowAction(m, "toggle_tiling") }},
		{"open left", open("left")},
		{"open right", open("right")},
		{"close", closeFocusedWindow},
		{"open", open("auto")},
		{"minimize the first", minimize("w0")},
		{"restore the first", restore},
		{"minimize one in the middle", minimize("w3")},
		{"restore the one in the middle", restore},
		{"another screen", func(m Model) Model { return resize(m, 90, 21) }},
	}
	for _, layout := range []string{"columns", "rows", "all"} {
		m := smallDesk(t, 80, 24, 7)
		m.tilingLayout = layout
		for _, step := range steps {
			m = completeAnimations(step.do(m))
			checkTiles(t, m, layout+", "+step.name)
		}
		m = completeAnimations(windowAction(m, "show_desktop"))
		if n := m.wm.VisibleCount(); n > 0 {
			t.Errorf("%s: %d windows are left on the desktop", layout, n)
		}
		m.closeAllTerminals()
	}
}

// Overlapping tiles change places like others.
func TestSwapOverlappingTiles(t *testing.T) {
	tests := []struct {
		action        string
		width, height int
		forth, back   string
		next          int // where the tile is that forth leads to
	}{
		{"tile_columns", 80, 24, "swap_left", "swap_right", -1},
		{"tile_columns", 80, 24, "swap_right", "swap_left", 1},
		{"tile_rows", 80, 24, "swap_up", "swap_down", -1},
		{"tile_rows", 80, 24, "swap_down", "swap_up", 1},
		{"tile_rows", 80, 14, "swap_up", "swap_down", -1},
		{"tile_rows", 80, 14, "swap_down", "swap_up", 1},
		{"tile_all", 45, 9, "swap_left", "swap_right", -1},
		{"tile_all", 45, 9, "swap_right", "swap_left", 1},
		{"tile_all", 45, 9, "swap_up", "swap_down", -3},
		{"tile_all", 45, 9, "swap_down", "swap_up", 3},
	}
	for _, tt := range tests {
		m := smallDesk(t, tt.width, tt.height, 9)
		m.wm.FocusWindow("w4")
		m = windowAction(m, tt.action)
		checkTiles(t, m, tt.action)
		w, other := m.wm.WindowByID("w4"), m.wm.WindowByID(fmt.Sprintf("w%d", 4+tt.next))
		if !w.Rect.Overlaps(other.Rect) {
			t.Fatalf("%s: %v and %v do not overlap", tt.action, w.Rect, other.Rect)
		}
		from, to := w.Rect, other.Rect
		m = windowAction(m, tt.forth)
		if w.Rect != to || other.Rect != from {
			t.Errorf("%s, %s: %v and %v, want %v and %v", tt.action, tt.forth, w.Rect, other.Rect, to, from)
		}
		checkTiles(t, m, tt.action+", "+tt.forth)
		m = windowAction(m, tt.back)
		if w.Rect != from || other.Rect != to {
			t.Errorf("%s, %s and %s: %v and %v, want %v and %v", tt.action, tt.forth, tt.back, w.Rect, other.Rect, from, to)
		}
		checkTiles(t, m, tt.action+", "+tt.forth+" and "+tt.back)
	}
}

// The focused tile can hide a third one at its new place.
func TestSwapHidesNoTile(t *testing.T) {
	for _, tt := range []struct {
		width, height, windows int
		focused, swap          string
	}{
		{40, 24, 5, "w3", "swap_up"},
		{45, 20, 10, "w2", "swap_down"},
	} {
		for _, tiling := range []bool{false, true} {
			m := smallDesk(t, tt.width, tt.height, tt.windows)
			m.wm.FocusWindow(tt.focused)
			m = windowAction(m, "tile_all")
			m.tilingMode, m.tilingLayout = tiling, "all"
			checkTiles(t, m, "tile_all")
			m = windowAction(m, tt.swap)
			checkTiles(t, m, fmt.Sprintf("%dx%d, %s of %s, tiling mode: %v", tt.width, tt.height, tt.swap, tt.focused, tiling))
		}
	}
}

// Each window that goes away changes the z-order of the overlapping tiles that are left.
func TestShowDesktopHidesAllTiles(t *testing.T) {
	menuAction := func(m Model, action string) Model {
		ret, _ := m.executeMenuAction(action)
		return ret.(Model)
	}
	random := rand.New(rand.NewPCG(1, 2))
	for from, show := range map[string]func(Model, string) Model{"key": windowAction, "menu": menuAction} {
		for _, layout := range []string{"columns", "rows", "all"} {
			for n := 2; n <= 12; n++ {
				m := smallDesk(t, 80, 24, n)
				m.tilingMode, m.tilingLayout = true, layout
				m.applyTilingLayout()
				for range 5 {
					m.wm.FocusWindow(fmt.Sprintf("w%d", random.IntN(n)))
				}
				m = completeAnimations(show(m, "show_desktop"))
				if left := m.wm.VisibleCount(); left > 0 {
					t.Errorf("%s, %s: %d of %d windows are left", from, layout, left, n)
				}
			}
		}
	}
}

// Tiles that overlap do not lie above each other in the order in which they were used.
func TestFocusReturnsToTheWindowUsedBefore(t *testing.T) {
	alt := func(r rune) tea.Key { return tea.Key{Code: r, Mod: tea.ModAlt} }
	prefix := tea.Key{Code: 'a', Mod: tea.ModCtrl}
	for how, keys := range map[string][]tea.Key{
		"close":           {prefix, letter('w'), letter('y')},
		"minimize":        {prefix, letter('m')},
		"previous window": {alt('[')},
	} {
		for _, tiling := range []bool{false, true} {
			for used := range 6 {
				m := smallDesk(t, 80, 24, 6)
				m = windowAction(m, "tile_columns")
				m.tilingMode = tiling
				want := fmt.Sprintf("w%d", used)
				m.wm.FocusWindow(want)
				m.wm.AddWindow(window.NewWindow("new", "new", geometry.Rect{Y: 1, Width: 60, Height: 12}, nil))
				m = windowAction(m, "tile_columns")
				m = completeAnimations(pressKeys(m, keys...))
				if got := focusedTitle(m); got != want {
					t.Errorf("%s, tiling mode %v: the focus goes to %s, want %s", how, tiling, got, want)
				}
				if tiling {
					checkTiles(t, m, how+", focus on "+want)
				}
			}
		}
	}
}

// In tiling mode, some of each tile can be seen, wherever the focus goes.
func TestFocusHidesNoTile(t *testing.T) {
	click := func(m Model, w *window.Window) Model {
		for x := w.Rect.X; x < w.Rect.Right(); x++ {
			if at := (geometry.Point{X: x, Y: 12}); m.wm.WindowAt(at) == w {
				m = update(m, tea.MouseClickMsg{X: at.X, Y: at.Y, Button: tea.MouseLeft})
				return update(m, tea.MouseReleaseMsg{X: at.X, Y: at.Y, Button: tea.MouseLeft})
			}
		}
		return m
	}
	alt := func(r rune) func(Model, *window.Window) Model {
		return func(m Model, _ *window.Window) Model { return pressKeys(m, tea.Key{Code: r, Mod: tea.ModAlt}) }
	}
	for how, next := range map[string]func(m Model, w *window.Window) Model{
		"click":           click,
		"Tab":             func(m Model, _ *window.Window) Model { return pressKeys(m, tea.Key{Code: tea.KeyTab}) },
		"next window":     alt(']'),
		"previous window": alt('['),
	} {
		for n := 2; n <= 9; n++ {
			m := smallDesk(t, 80, 24, n)
			m.defaultTerminalMode = false
			m.tilingMode, m.tilingLayout = true, "columns"
			m.applyTilingLayout()
			visited := map[string]int{}
			for i, w := range m.wm.VisibleInOrder() {
				m = next(m, w)
				visited[focusedTitle(m)]++
				checkTiles(t, m, fmt.Sprintf("%d columns, %s, step %d", n, how, i+1))
			}
			if len(visited) != n {
				t.Errorf("%s: %d steps lead to %v", how, n, visited)
			}
		}
	}
}

func TestNumberKeyShowsWindowOfFixedSize(t *testing.T) {
	m := smallDesk(t, 120, 24, 3)
	m.dock.MinimizeToDock = true
	fixed := m.wm.WindowByID("w0")
	fixed.Resizable, fixed.Rect = false, geometry.Rect{X: 10, Y: 1, Width: 30, Height: 15}
	m.tilingMode, m.tilingLayout = true, "columns"
	m.applyTilingLayout()
	m.wm.FocusWindow("w0")
	m = completeAnimations(prefixed(m, letter('m')))
	for _, number := range "231" {
		m = completeAnimations(prefixed(m, letter(number)))
	}
	if got := focusedTitle(m); got != "w0" {
		t.Errorf("the key 1 leads to %s", got)
	}
	checkTiles(t, m, "a number key")
}
