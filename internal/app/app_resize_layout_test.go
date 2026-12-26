package app

import (
	"testing"

	"github.com/icex/termdesk/internal/notification"
	"github.com/icex/termdesk/internal/window"
	"github.com/icex/termdesk/pkg/geometry"

	tea "charm.land/bubbletea/v2"
)

func resize(m Model, w, h int) Model {
	u, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	return u.(Model)
}

func resizeTo(m Model, w, h int) Model {
	return completeAnimations(resize(m, w, h))
}

// Phone attaches, opens and maximizes a terminal; a desktop then attaches to
// the same session. The window must fill the desktop, not stay phone-sized.
func TestMaximizedOnPhoneStaysMaximizedOnDesktop(t *testing.T) {
	m := New()
	m.tour.Skip()
	m = resizeTo(m, 45, 30)

	m.openTerminalWindowWith("/bin/cat", nil, "", "")
	m = completeAnimations(m)
	fw := m.wm.FocusedWindow()
	if !fw.AutoMaximized || fw.Rect != m.wm.WorkArea() {
		t.Fatalf("new window on phone = %v auto=%v, want auto-maximized %v", fw.Rect, fw.AutoMaximized, m.wm.WorkArea())
	}

	u, _ := m.executeAction("maximize", tea.KeyPressMsg(tea.Key{}), "")
	m = completeAnimations(u.(Model))
	if fw.AutoMaximized || !fw.IsMaximized() {
		t.Fatalf("maximize on auto-maximized window: max=%v auto=%v, want explicit", fw.IsMaximized(), fw.AutoMaximized)
	}

	m = resizeTo(m, 200, 60)
	if fw.Rect != m.wm.WorkArea() {
		t.Errorf("after desktop attach = %v, want %v", fw.Rect, m.wm.WorkArea())
	}
}

func TestAutoMaximizedRestoresOnDesktop(t *testing.T) {
	m := New()
	m.tour.Skip()
	m = resizeTo(m, 45, 30)
	m.openTerminalWindowWith("/bin/cat", nil, "", "")
	m = completeAnimations(m)
	fw := m.wm.FocusedWindow()

	m = resizeTo(m, 200, 60)
	if fw.IsMaximized() || fw.Rect == m.wm.WorkArea() {
		t.Errorf("auto-maximized window should restore on a big screen, got %v max=%v", fw.Rect, fw.IsMaximized())
	}
}

// Touch taps report a motion event at the click position; that must not
// count as dragging the window out of its maximized state.
func TestTapOnMaximizedTitleBarKeepsMaximized(t *testing.T) {
	m := setupReadyModel()
	m.openTerminalWindowWith("/bin/cat", nil, "", "")
	m = completeAnimations(m)
	fw := m.wm.FocusedWindow()
	u, _ := m.executeAction("maximize", tea.KeyPressMsg(tea.Key{}), "")
	m = completeAnimations(u.(Model))

	x, y := fw.Rect.X+2, fw.Rect.Y
	u, _ = m.Update(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
	m = u.(Model)
	u, _ = m.Update(tea.MouseMotionMsg{X: x, Y: y, Button: tea.MouseLeft})
	m = u.(Model)
	u, _ = m.Update(tea.MouseReleaseMsg{X: x, Y: y, Button: tea.MouseLeft})
	m = u.(Model)

	if !fw.IsMaximized() || fw.Rect != m.wm.WorkArea() {
		t.Errorf("after tap = %v max=%v, want maximized %v", fw.Rect, fw.IsMaximized(), m.wm.WorkArea())
	}
}

func TestSnappedWindowFollowsResize(t *testing.T) {
	m := setupReadyModel()
	m.openTerminalWindowWith("/bin/cat", nil, "", "")
	m = completeAnimations(m)
	fw := m.wm.FocusedWindow()
	u, _ := m.executeAction("snap_right", tea.KeyPressMsg(tea.Key{}), "")
	m = completeAnimations(u.(Model))

	m = resizeTo(m, 200, 60)
	if want := window.SnapRect(fw, window.SnapRightHalf, m.wm.WorkArea()); fw.Rect != want {
		t.Errorf("snapped right after resize = %v, want %v", fw.Rect, want)
	}

	// Phone-sized: full screen; back to desktop: snapped again.
	m = resizeTo(m, 45, 30)
	if fw.Rect != m.wm.WorkArea() {
		t.Errorf("snapped window on phone = %v, want %v", fw.Rect, m.wm.WorkArea())
	}
	m = resizeTo(m, 160, 50)
	if want := window.SnapRect(fw, window.SnapRightHalf, m.wm.WorkArea()); fw.Rect != want {
		t.Errorf("snapped right after phone round trip = %v, want %v", fw.Rect, want)
	}
}

// A game is as big on the desktop as before, after a phone was attached.
func TestFixedSizeOutlastsSmallScreen(t *testing.T) {
	m := setupDesktop(t)
	w := openEcho(t, &m, "game")
	w.Resizable = false
	m = completeAnimations(m)
	before := w.Rect
	m = resizeTo(m, 50, 15)
	if w.Rect.Width > 50 || w.Rect.Height > 13 {
		t.Errorf("%v does not fit on the phone", w.Rect)
	}
	if saved := m.captureWorkspaceState().Windows[0]; saved.Width != before.Width || saved.Height != before.Height {
		t.Errorf("the size %dx%d is saved, want %dx%d", saved.Width, saved.Height, before.Width, before.Height)
	}
	m = resizeTo(m, 120, 40)
	if w.Rect.Width != before.Width || w.Rect.Height != before.Height {
		t.Errorf("%v becomes %v", before, w.Rect)
	}
	if term, cr := m.terminals[w.ID], w.ContentRect(); term.Width() != cr.Width || term.Height() != cr.Height {
		t.Errorf("the program has %dx%d cells, its window %dx%d", term.Width(), term.Height(), cr.Width, cr.Height)
	}
}

func TestFixedSizeOpenedOnSmallScreen(t *testing.T) {
	for _, tiling := range []bool{false, true} {
		m := setupDesktop(t)
		m.tilingMode = tiling
		m.openFixedTerminalWindow("/bin/cat", nil, 70, 45, "game")
		w := m.wm.FocusedWindow()
		fits := func(when string) {
			t.Helper()
			want := geometry.Rect{X: 25, Y: 1, Width: 70, Height: 38}
			if term := m.terminals[w.ID]; w.Rect != want || term.Height() != w.ContentRect().Height {
				t.Errorf("tiling %v, %s: %v with %d lines, want %v", tiling, when, w.Rect, term.Height(), want)
			}
		}
		fits("opened")
		m = completeAnimations(m)
		fits("after the animation")
		m = resizeTo(m, 120, 60)
		if w.Rect.Height != 45 {
			t.Errorf("tiling %v: %v on a large screen", tiling, w.Rect)
		}
	}
}

// The host can shrink to any size at any moment, whatever is open.
func TestTinyScreens(t *testing.T) {
	press := func(button tea.MouseButton, x, y int) func(*Model) {
		return func(m *Model) {
			u, _ := m.Update(tea.MouseClickMsg{X: x, Y: y, Button: button})
			*m = u.(Model)
		}
	}
	screens := map[string]func(*Model){
		"desktop":   func(m *Model) {},
		"tiling":    func(m *Model) { m.tilingMode = true; m.tilingLayout = "all" },
		"drag":      press(tea.MouseLeft, 50, 11),
		"help":      func(m *Model) { m.modal = m.helpOverlay() },
		"about":     func(m *Model) { m.modal = m.aboutOverlay() },
		"clipboard": func(m *Model) { m.clipboard.Copy("some copied text"); m.clipboard.ShowHistory() },
		"toast":     func(m *Model) { m.notifications.Push("A title", "a longer message", notification.Info) },
		"notifications": func(m *Model) {
			m.notifications.Push("A title", "a longer message", notification.Info)
			m.notifications.ShowCenter()
		},
		"launcher":      func(m *Model) { m.launcher.Toggle() },
		"context menu":  press(tea.MouseRight, 100, 30),
		"quit":          func(m *Model) { m.confirmClose = &ConfirmDialog{Title: "Quit termdesk?", IsQuit: true} },
		"rename":        func(m *Model) { m.renameDialog = &RenameDialog{WindowID: "w0", Text: []rune("name")} },
		"buffer name":   func(m *Model) { m.bufferNameDialog = &BufferNameDialog{Text: []rune("name")} },
		"theme picker":  func(m *Model) { m.openThemePickerForFocused() },
		"new workspace": func(m *Model) { m.newWorkspaceDialog = makeNewWorkspaceDialog("/tmp") },
		"workspaces": func(m *Model) {
			m.workspacePickerVisible = true
			m.workspaceList = []string{"/home/user/project/.termdesk-workspace.toml"}
			m.workspaceWindowCounts = []int{3}
		},
		"expose":        func(m *Model) { m.enterExpose() },
		"expose filter": func(m *Model) { m.enterExpose(); m.exposeFilter = "w" },
		"copy mode":     func(m *Model) { m.enterCopyModeForFocusedWindow() },
		"quake":         func(m *Model) { m.toggleQuakeTerminal() },
		"quake drag":    func(m *Model) { m.toggleQuakeTerminal(); press(tea.MouseLeft, 50, m.quakeFullHeight()-1)(m) },
		"show keys":     func(m *Model) { m.showKeys = true; m.recordShowKey("a", "x") },
		"tour":          func(m *Model) { m.tour.Active = true },
	}
	for i, menu := range setupReadyModel().menuBar.Menus {
		screens["menu "+menu.Label] = func(m *Model) { m.menuBar.OpenMenu(i) }
	}
	for i, section := range setupReadyModel().settings.Sections {
		screens["settings "+section.Title] = func(m *Model) { m.showSettings(); m.settings.SetTab(i) }
	}
	for name, open := range screens {
		for _, animations := range []bool{false, true} {
			m := steppingModel(false)
			m.animationsOn = animations
			split := m.wm.WindowByID("w0")
			split.SplitRoot = &window.SplitNode{Dir: window.SplitHorizontal, Ratio: 0.5, Children: [2]*window.SplitNode{{TermID: "w0"}, {TermID: "w3"}}}
			split.FocusedPane = "w3"
			open(&m)
			for _, size := range [][2]int{{0, 0}, {1, 1}, {4, 12}, {8, 9}, {13, 12}, {20, 8}, {34, 9}, {40, 3}, {40, 12}} {
				func() {
					defer func() {
						if e := recover(); e != nil {
							t.Errorf("%s, animations %v, %v: %v", name, animations, size, e)
						}
					}()
					m = resize(m, size[0], size[1])
					m.View()
					for _, msg := range []tea.Msg{
						tea.KeyPressMsg{Code: tea.KeyTab},
						tea.MouseMotionMsg{X: size[0] / 2, Y: size[1] / 2, Button: tea.MouseLeft},
						tea.MouseWheelMsg{X: size[0] / 2, Y: size[1] / 2, Button: tea.MouseWheelDown},
					} {
						u, _ := m.Update(msg)
						m = u.(Model)
					}
					m.View()
				}()
			}
			m.closeAllTerminals()
		}
	}
}
