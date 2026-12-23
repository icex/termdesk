package app

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func tooltipModel(t *testing.T) Model {
	t.Helper()
	m := setupReadyModel()
	x := m.dock.ItemCenterX(0)
	updated, _ := m.Update(tea.MouseMotionMsg(tea.Mouse{X: x, Y: m.height - 1}))
	m = updated.(Model)
	if m.tooltipText == "" {
		t.Fatal("dock hover did not show a tooltip")
	}
	return m
}

func TestTooltipDismissedWithoutMouseMotion(t *testing.T) {
	for name, msg := range map[string]tea.Msg{
		"touch click": tea.MouseClickMsg(tea.Mouse{X: 60, Y: 20, Button: tea.MouseLeft}),
		"release":     tea.MouseReleaseMsg(tea.Mouse{X: 60, Y: 20, Button: tea.MouseLeft}),
		"scroll":      tea.MouseWheelMsg(tea.Mouse{X: 60, Y: 20, Button: tea.MouseWheelDown}),
		"key":         tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}),
		"paste":       tea.PasteMsg{Content: "text"},
		"tab blur":    tea.BlurMsg{},
		"tab focus":   tea.FocusMsg{},
		"resize":      tea.WindowSizeMsg{Width: 120, Height: 40},
	} {
		t.Run(name, func(t *testing.T) {
			m := tooltipModel(t)
			// Use distinctive text to prove the cached frame is also cleared.
			m.tooltipText = "stale-tooltip-marker"
			if !strings.Contains(ansi.Strip(m.View().Content), m.tooltipText) {
				t.Fatal("tooltip missing from initial frame")
			}
			updated, _ := m.Update(msg)
			m = updated.(Model)
			if m.tooltipText != "" {
				t.Errorf("tooltip remained visible: %q", m.tooltipText)
			}
			if strings.Contains(ansi.Strip(m.View().Content), "stale-tooltip-marker") {
				t.Error("cached frame still contains dismissed tooltip")
			}
			if m.dock.HoverIndex != -1 {
				t.Error("mouse dock highlight remained active")
			}
		})
	}
}

func TestTooltipExpiryWithoutFocusReports(t *testing.T) {
	m := tooltipModel(t)
	oldExpiry := tooltipExpiredMsg(m.tooltipGeneration)
	updated, _ := m.Update(oldExpiry)
	m = updated.(Model)
	if m.tooltipText != "" || m.dock.HoverIndex != -1 {
		t.Fatal("unattended tooltip did not expire")
	}

	// Returning to the same item must create a new lifetime. A previously
	// queued timer must not erase the new tooltip, even when its text matches.
	x := m.dock.ItemCenterX(0)
	updated, cmd := m.Update(tea.MouseMotionMsg(tea.Mouse{X: x, Y: m.height - 1}))
	m = updated.(Model)
	if m.tooltipText == "" || cmd == nil {
		t.Fatal("fresh hover did not show a tooltip with expiry")
	}
	updated, _ = m.Update(oldExpiry)
	m = updated.(Model)
	if m.tooltipText == "" {
		t.Fatal("old timer dismissed a newer tooltip")
	}
	generation := m.tooltipGeneration
	updated, cmd = m.Update(tea.MouseMotionMsg(tea.Mouse{X: x, Y: m.height - 1}))
	m = updated.(Model)
	if cmd != nil || m.tooltipGeneration != generation {
		t.Fatal("motion within an item queued another expiry timer")
	}
}

func TestTooltipDismissalPreservesDockKeyboardNavigation(t *testing.T) {
	m := setupReadyModel()
	m.enterDockFocus(0)
	updated, cmd := m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyRight}))
	m = updated.(Model)
	if !m.dockFocused || m.dock.HoverIndex != 1 {
		t.Fatal("tooltip dismissal reset dock keyboard selection")
	}
	if m.tooltipText != m.dock.Items[1].TooltipText() || cmd == nil {
		t.Fatal("keyboard navigation did not show the next tooltip with expiry")
	}
	updated, _ = m.Update(tooltipExpiredMsg(m.tooltipGeneration))
	m = updated.(Model)
	if m.tooltipText != "" || m.dock.HoverIndex != 1 {
		t.Fatal("tooltip expiry changed dock keyboard selection")
	}
}
