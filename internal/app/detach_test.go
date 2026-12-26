package app

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// The report of the release would come to the shell if the client was gone by then.
func TestDetachInMenuWaitsForRelease(t *testing.T) {
	clicked := func(t *testing.T) (m Model, at tea.Mouse) {
		m = setupReadyModel()
		m = send(m, tea.MouseClickMsg{X: 3, Y: 0, Button: tea.MouseLeft}) // File
		for y := range m.height {
			i := m.menuBar.DropdownItemAtY(y - 2)
			if i >= 0 && m.menuBar.Menus[0].Items[i].Action == "detach" {
				at = tea.Mouse{X: 6, Y: y, Button: tea.MouseLeft}
			}
		}
		if at.Y == 0 {
			t.Fatal("no Detach in the menu")
		}
		sent := captureStdout(t, func() { m = send(m, tea.MouseClickMsg(at)) })
		if sent != "" {
			t.Errorf("the press sends %q", sent)
		}
		return m, at
	}
	t.Run("released", func(t *testing.T) {
		m, at := clicked(t)
		sent := captureStdout(t, func() {
			m = send(m, tea.MouseReleaseMsg(at))
			m = send(m, detachMsg{})
			m = send(m, tea.MouseReleaseMsg(at))
		})
		if strings.Count(sent, "detach") != 1 {
			t.Errorf("got %q", sent)
		}
	})
	t.Run("another client attaches", func(t *testing.T) {
		m, at := clicked(t)
		sent := captureStdout(t, func() {
			m = send(m, tea.WindowSizeMsg{Width: m.width, Height: m.height}) // comes with each client
			m = send(m, detachMsg{})
			m = send(m, tea.MouseReleaseMsg(at))
		})
		if sent != "" {
			t.Errorf("the other client gets %q", sent)
		}
	})
	t.Run("no report", func(t *testing.T) {
		m, at := clicked(t)
		sent := captureStdout(t, func() {
			m = send(m, detachMsg{})
			m = send(m, tea.MouseReleaseMsg(at))
		})
		if strings.Count(sent, "detach") != 1 {
			t.Errorf("got %q", sent)
		}
	})
}
