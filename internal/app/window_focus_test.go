package app

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/icex/termdesk/internal/window"
	"github.com/icex/termdesk/internal/workspace"
)

// focusedTitle returns the title of the window that has the focus.
func focusedTitle(m Model) string {
	fw := m.wm.FocusedWindow()
	switch {
	case fw == nil:
		return "nothing"
	case fw.Minimized:
		return fw.Title + ", which is minimized"
	}
	return fw.Title
}

// checkTyping checks that the keyboard belongs to a window that can be seen.
func checkTyping(t *testing.T, m Model, when, want string) {
	t.Helper()
	if got := focusedTitle(m); got != want || m.inputMode != ModeTerminal {
		t.Errorf("%s: the focus is at %s in mode %v, want %s in Terminal mode", when, got, m.inputMode, want)
		return
	}
	m = pressKeys(m, letter('x'), tea.Key{Code: tea.KeyEnter})
	waitForText(t, m.terminals[m.wm.FocusedWindow().ID], want+" got x")
}

func openEchos(t *testing.T, m *Model, names ...string) (windows []*window.Window) {
	t.Helper()
	for _, name := range names {
		windows = append(windows, openEcho(t, m, name))
	}
	return windows
}

// minimized returns a desktop with two windows, and a third one in the dock.
func minimized(t *testing.T, tiling bool) Model {
	t.Helper()
	m := setupDesktop(t)
	m.tilingMode = tiling
	openEchos(t, &m, "ant", "bee", "cat")
	return completeAnimations(prefixed(m, letter('m')))
}

func TestCloseFocusesWindowThatCanBeSeen(t *testing.T) {
	m := minimized(t, false)
	checkTyping(t, m, "before", "bee")
	m = completeAnimations(pressKeys(prefixed(m, letter('w')), letter('y')))
	checkTyping(t, m, "after closing bee", "ant")
	m = completeAnimations(pressKeys(prefixed(m, letter('w')), letter('y')))
	if got := focusedTitle(m); got != "nothing" || m.inputMode != ModeNormal {
		t.Errorf("only a minimized window is left: the focus is at %s in mode %v", got, m.inputMode)
	}
}

// openDockMenu clicks with the right button on a window in the dock.
func openDockMenu(t *testing.T, m Model, title string) Model {
	t.Helper()
	i := slices.Index(dockTitles(&m), title)
	for x := range m.width {
		item := m.dock.ItemAtX(x)
		if i >= 0 && item >= 0 && m.dock.Items[item].FullTitle == title {
			m = send(m, tea.MouseClickMsg(tea.Mouse{X: x, Y: m.height - 1, Button: tea.MouseRight}))
			break
		}
	}
	if m.contextMenu == nil || !m.contextMenu.Visible {
		t.Fatalf("no menu for %s in the dock", title)
	}
	return m
}

func TestDockMenuOfMinimizedWindow(t *testing.T) {
	desktop := tea.MouseClickMsg(tea.Mouse{Y: 37, Button: tea.MouseLeft})
	for _, always := range []bool{true, false} {
		for name, leave := range map[string]tea.Msg{"Escape": tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}), "a click": desktop} {
			m := minimized(t, false)
			m.defaultTerminalMode, m.inputMode = always, ModeTerminal
			m = send(openDockMenu(t, m, "cat"), leave)
			checkTyping(t, m, fmt.Sprintf("menu left with %s, default mode %v", name, always), "bee")

			m = minimized(t, false)
			m.defaultTerminalMode, m.inputMode = always, ModeNormal
			m = send(openDockMenu(t, m, "cat"), leave)
			if m.inputMode != ModeNormal || focusedTitle(m) != "bee" {
				t.Errorf("menu left with %s in Normal mode: the focus is at %s in mode %v", name, focusedTitle(m), m.inputMode)
			}
		}
	}

	tiling, maximized, fixed := false, false, false
	choose := func(action string) Model {
		t.Helper()
		m := minimized(t, tiling)
		if cat := m.wm.InOrder()[2]; maximized {
			window.Maximize(cat, m.wm.WorkArea())
		} else if fixed {
			cat.Resizable = false
		}
		m = openDockMenu(t, m, "cat")
		for range m.contextMenu.Items {
			if m.contextMenu.SelectedAction() == action {
				return completeAnimations(pressKeys(m, tea.Key{Code: tea.KeyEnter}))
			}
			m = pressKeys(m, tea.Key{Code: tea.KeyDown})
		}
		t.Fatalf("no %s in the menu", action)
		return m
	}
	checkTyping(t, choose("dock_focus_window"), "Focus", "cat")
	checkTyping(t, choose("minimize"), "Minimize", "bee")
	var m Model
	for _, tiling = range []bool{false, true} {
		for _, maximized = range []bool{false, true} {
			m = choose("maximize")
			when := fmt.Sprintf("Maximize, maximized before: %v, tiling: %v", maximized, tiling)
			checkTyping(t, m, when, "cat")
			if !m.wm.FocusedWindow().IsMaximized() {
				t.Errorf("%s: the window is not maximized", when)
			}
		}
	}
	tiling, maximized, fixed = false, false, true
	if m = choose("maximize"); m.wm.FocusedWindow().IsMaximized() {
		t.Error("a window of a fixed size is maximized")
	}
	checkTyping(t, m, "Maximize, fixed size", "cat")
	fixed = false
	checkTyping(t, pressKeys(choose("close_window"), letter('n')), "Close, but not really", "bee")
	m = completeAnimations(pressKeys(choose("close_window"), letter('y')))
	checkTyping(t, m, "Close", "bee")
	if got := dockTitles(&m); !slices.Equal(got, []string{"ant", "bee"}) {
		t.Errorf("Close: the dock lists %q", got)
	}

	tiling = true
	m = choose("dock_focus_window")
	checkTyping(t, m, "Focus a tile", "cat")
	for _, a := range m.wm.Windows() {
		for _, b := range m.wm.Windows() {
			if a != b && a.Rect.Overlaps(b.Rect) {
				t.Errorf("Focus a tile: %s at %v overlaps %s at %v", a.Title, a.Rect, b.Title, b.Rect)
			}
		}
	}
}

// A minimized window keeps its place, but nothing of it is there.
func TestRightClickWhereMinimizedWindowWas(t *testing.T) {
	m := setupDesktop(t)
	ant := openEchos(t, &m, "ant")[0]
	m = completeAnimations(prefixed(m, letter('m')))
	m = send(m, tea.MouseClickMsg(tea.Mouse{X: ant.Rect.X + 4, Y: ant.Rect.Y, Button: tea.MouseRight}))
	if got := focusedTitle(m); got != "nothing" {
		t.Errorf("the click focuses %s", got)
	}
	if m.contextMenu == nil || m.contextMenu.Items[0].Action != "new_terminal" {
		t.Errorf("the menu is not that of the desktop: %+v", m.contextMenu)
	}
}

func TestRestoreFocusesTopmostWindowThatCanBeSeen(t *testing.T) {
	m := setupDesktop(t)
	openWindows(&m, "ant", "bee", "cat")
	cat := m.wm.FocusedWindow()
	dir := t.TempDir()
	state := m.captureWorkspaceState()
	for i := range state.Windows {
		state.Windows[i].Minimized = state.Windows[i].ID == cat.ID
	}
	if err := workspace.SaveWorkspace(state, dir); err != nil {
		t.Fatal(err)
	}
	saved, err := workspace.LoadWorkspace(dir)
	if err != nil {
		t.Fatal(err)
	}
	saved.Trusted = true
	next := setupDesktop(t)
	defer next.closeAllTerminals()
	next.restoreWorkspace(saved, "")
	if got := focusedTitle(next); got != "bee" {
		t.Errorf("the focus is at %s, want bee", got)
	}
}

// On a small screen each window covers all others.
func TestRestoredWindowIsOnTopOnSmallScreen(t *testing.T) {
	for _, tiling := range []bool{false, true} {
		m := setupDesktop(t)
		m.setScreenSize(45, 30)
		m.tilingMode = tiling
		ant := openEchos(t, &m, "ant", "bee", "cat")[0]
		m = completeAnimations(prefixed(m, letter('1')))
		m = completeAnimations(prefixed(m, letter('m')))
		m = completeAnimations(prefixed(m, letter('1')))
		checkTyping(t, m, fmt.Sprintf("tiling %v", tiling), "ant")
		if m.wm.Covered(ant) {
			t.Errorf("tiling %v: the window that has the focus is covered", tiling)
		}
	}
}

// Older versions saved tiles without any height when there were too many. A split
// window can also be too small for all of its panes.
func TestRestoreStartsProgramsInSmallWindows(t *testing.T) {
	m := setupDesktop(t)
	openEchos(t, &m, "ant", "bee", "cat")
	m.splitPane(window.SplitVertical)
	m.splitPane(window.SplitVertical)
	defer m.closeAllTerminals()
	dir := t.TempDir()
	if err := workspace.SaveWorkspace(m.captureWorkspaceState(), dir); err != nil {
		t.Fatal(err)
	}
	path := workspace.GetWorkspacePath(dir)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	height := 0
	old := regexp.MustCompile(`(?m)^height = \d+$`).ReplaceAllStringFunc(string(data), func(string) string {
		height++
		return fmt.Sprintf("height = %d", height-1)
	})
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	saved, err := workspace.LoadWorkspace(dir)
	if err != nil {
		t.Fatal(err)
	}
	if height != 3 || len(saved.Windows) != 3 {
		t.Fatalf("%d heights, %d windows", height, len(saved.Windows))
	}
	saved.Trusted = true
	next := setupDesktop(t)
	defer next.closeAllTerminals()
	next.restoreWorkspace(saved, "")
	for _, w := range next.wm.Windows() {
		if area := w.ContentRect(); area.Width < 1 || area.Height < 1 {
			t.Errorf("%s at %v shows nothing", w.Title, w.Rect)
		}
		ids := []string{w.ID}
		if w.IsSplit() {
			ids = w.SplitRoot.AllTermIDs()
		}
		for i, id := range ids {
			if next.terminals[id] == nil {
				t.Errorf("%s at %v: pane %d of %d has no program", w.Title, w.Rect, i+1, len(ids))
			}
		}
	}
	if len(next.terminals) != len(m.terminals) || len(m.terminals) != 5 {
		t.Errorf("%d of %d programs, want 5", len(next.terminals), len(m.terminals))
	}
}
