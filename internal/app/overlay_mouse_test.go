package app

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/icex/termdesk/internal/contextmenu"
	"github.com/icex/termdesk/pkg/geometry"
)

// overlays opens each overlay that takes the keyboard.
var overlays = map[string]func(m *Model){
	"modal":               func(m *Model) { m.modal = m.helpOverlay() },
	"confirm":             func(m *Model) { m.confirmClose = &ConfirmDialog{Title: "Close?", WindowID: "right"} },
	"rename":              func(m *Model) { m.renameDialog = &RenameDialog{WindowID: "right"} },
	"buffer name":         func(m *Model) { m.bufferNameDialog = &BufferNameDialog{} },
	"new workspace":       func(m *Model) { m.newWorkspaceDialog = &NewWorkspaceDialog{DirPath: "/"} },
	"theme picker":        func(m *Model) { m.themePicker = &ThemePickerDialog{WindowID: "right", Choices: []string{"", "a", "b"}} },
	"launcher":            func(m *Model) { m.launcher.Show() },
	"settings":            func(m *Model) { m.showSettings() },
	"clipboard":           func(m *Model) { m.clipboard.Copy("text"); m.clipboard.ShowHistory() },
	"notification center": func(m *Model) { m.notifications.ShowCenter() },
	"workspace picker":    func(m *Model) { m.workspacePickerVisible = true },
	"tour":                func(m *Model) { m.tour.Active = true },
	"context menu":        func(m *Model) { m.contextMenu = contextmenu.DesktopMenu(60, 20, ctxMenuKB(m.keybindings)) },
}

func TestOverlaysCoverTheWindows(t *testing.T) {
	for name, open := range overlays {
		for _, quake := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, quake %v", name, quake), func(t *testing.T) {
				m := quakeModel(t)
				m.focusFollowsMouse = true
				area := mouseProgram(t, m, "right", "1003;1006")
				if quake {
					m = send(m, tea.KeyPressMsg(tea.Key{Code: '`', Mod: tea.ModCtrl}))
				}
				open(&m)
				left := m.wm.WindowByID("left").ContentRect()
				on := func(x, y int, b tea.MouseButton) tea.Mouse { return tea.Mouse{X: x, Y: y, Button: b} }

				// None of these is inside a dialog.
				m = send(m,
					tea.MouseMotionMsg(on(area.Right()-2, area.Y+1, tea.MouseNone)),
					tea.MouseMotionMsg(on(left.X+1, left.Bottom()-1, tea.MouseNone)),
					tea.MouseWheelMsg(on(left.X+1, left.Bottom()-1, tea.MouseWheelUp)),
					tea.MouseWheelMsg(on(area.Right()-2, area.Y+1, tea.MouseWheelUp)),
				)
				if m.copySnapshot != nil {
					t.Errorf("the wheel scrolled %q", m.copySnapshot.WindowID)
				}
				if w := m.wm.FocusedWindow(); w.ID != "right" {
					t.Errorf("moving the pointer focused %q", w.ID)
				}
				menu := m.contextMenu
				m = send(m, tea.MouseClickMsg(on(left.X+1, left.Y-1, tea.MouseRight)), tea.MouseReleaseMsg(on(left.X+1, left.Y-1, tea.MouseRight)))
				if m.contextMenu != menu {
					t.Error("a right click opened a menu")
				}
				open(&m) // the click may have closed it
				m = send(m,
					tea.MouseClickMsg(on(left.X+1, left.Bottom()-1, tea.MouseLeft)),
					tea.MouseReleaseMsg(on(left.X+1, left.Bottom()-1, tea.MouseLeft)),
				)
				if w := m.wm.FocusedWindow(); w.ID != "right" {
					t.Errorf("a click focused %q", w.ID)
				}
				wantInput(t, m, "right", "")
			})
		}
	}
}

func TestWheelInOverlays(t *testing.T) {
	m := scrollableModel(t)
	m.modal = &ModalOverlay{Title: "Long", Lines: strings.Split(strings.Repeat("line\n", 200), "\n")}
	at := mouseAt(geometry.Rect{Width: m.width, Height: m.height})
	m = wheel(m, at, tea.MouseWheelDown, tea.MouseWheelDown, tea.MouseWheelUp)
	if m.modal.ScrollY != 1 {
		t.Errorf("modal scrolled to line %d, want 1", m.modal.ScrollY)
	}
	m.modal = nil

	for _, text := range []string{"one", "two", "three"} {
		m.clipboard.Copy(text)
	}
	m.clipboard.ShowHistory()
	m = wheel(m, at, tea.MouseWheelDown, tea.MouseWheelDown, tea.MouseWheelUp)
	if m.clipboard.SelectedIdx != 1 {
		t.Errorf("selected clipboard entry %d, want 1", m.clipboard.SelectedIdx)
	}
}

func TestBarsWorkNextToTheNotificationCenter(t *testing.T) {
	m := scrollableModel(t)
	m.notifications.ShowCenter()
	m.updateDockRunning()
	x, ok := 0, false
	for i, item := range m.dock.Items {
		if item.WindowID == "left" {
			x, ok = m.dock.ItemCenterX(i), true
		}
	}
	if !ok {
		t.Fatal("the window is not in the dock")
	}
	m = click(m, tea.Mouse{X: x, Y: m.height - 1})
	if w := m.wm.FocusedWindow(); w.ID != "left" {
		t.Errorf("%q has the focus, want left", w.ID)
	}
	_, _, barWidth := menuBarLayout(m.width, m.inputMode, m.prefixPending)
	for _, zone := range m.menuBar.RightZones(barWidth) {
		if zone.Type == "notification" {
			m = click(m, tea.Mouse{X: zone.Start, Y: 0})
		}
	}
	if m.notifications.CenterVisible() {
		t.Error("the bell did not close the notification center")
	}
}

func TestNoCursorOnOverlays(t *testing.T) {
	for name, open := range overlays {
		m := scrollableModel(t)
		if m.getNativeCursor() == nil {
			t.Fatal("no cursor in the terminal")
		}
		open(&m)
		if m.getNativeCursor() != nil {
			t.Errorf("%s: the cursor of the terminal shows through", name)
		}
	}
	m := scrollableModel(t)
	m.menuBar.OpenMenu(0)
	if m.getNativeCursor() != nil {
		t.Error("the cursor of the terminal shows through an open menu")
	}
}
