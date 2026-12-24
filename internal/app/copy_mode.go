package app

import (
	tea "charm.land/bubbletea/v2"

	"github.com/icex/termdesk/pkg/geometry"
)

// enterCopyModeForWindow starts copy mode in a window, in a split pane or in
// the quake terminal.
func (m *Model) enterCopyModeForWindow(termID string) {
	returnMode := m.inputMode
	if returnMode == ModeCopy {
		returnMode = m.copyReturnMode
	}
	m.exitCopyMode()
	m.copyReturnMode = returnMode
	m.inputMode = ModeCopy
	m.copySnapshot = captureCopySnapshot(termID, m.terminals[termID])

	// Start with the cursor in the middle of the visible content.
	if contentH := m.terminalArea(termID).Height; contentH > 0 {
		m.copyCursorY = mouseToAbsLine(contentH/2, 0, m.copySnapshot.ScrollbackLen(), contentH)
	}
}

func (m *Model) enterCopyModeForFocusedWindow() {
	m.enterCopyModeForWindow(m.focusedTermID())
}

// exitCopyMode cleanly exits copy mode, resetting all related state.
// Sets inputMode to ModeNormal as a safe default. Callers that need a
// different target mode (e.g. ModeTerminal) must override after calling.
func (m *Model) exitCopyMode() {
	m.scrollOffset = 0
	m.selActive = false
	m.selDragging = false
	m.inputMode = ModeNormal
	m.copySnapshot = nil
	m.copySearchActive = false
	m.copySearchQuery = ""
	m.copySearchDir = 0
	m.copySearchMatchCount = 0
	m.copySearchMatchIdx = 0
	m.copyCount = 0
	m.copyLastKey = ""
	m.copyCursorX = 0
	m.copyCursorY = 0
	if m.quakeReturnMode == ModeCopy {
		m.quakeReturnMode = m.copyReturnMode
	}
}

// leaveCopyMode ends copy mode where the user did not ask for another mode:
// typing goes on as if copy mode had not been started.
func (m *Model) leaveCopyMode() {
	mode := m.inputMode
	if mode == ModeCopy {
		mode = m.copyReturnMode
	}
	m.exitCopyMode()
	m.inputMode = mode
}

// syncCopyMode ends copy mode when the focus moves to another terminal or its
// own goes away, and makes sure that the terminal in use is not left frozen.
func (m *Model) syncCopyMode() {
	snap := m.copySnapshot
	if snap == nil {
		return
	}
	var shown, focused bool
	if snap.WindowID == quakeTermID {
		shown, focused = m.quakeVisible, m.quakeVisible
	} else if w := m.windowForTerminal(snap.WindowID); w != nil {
		shown = !w.Minimized && !w.Exited
		focused = w.Focused && activeTermID(w) == snap.WindowID &&
			(!m.quakeVisible || m.inputMode == ModeCopy)
	}
	inCopyMode := m.inputMode == ModeCopy
	if shown && m.terminals[snap.WindowID] == snap.term && focused == inCopyMode {
		return
	}
	m.leaveCopyMode()
	if inCopyMode {
		m.syncFocusInputMode()
	}
}

// wheelCopyMode scrolls the terminal in copy mode. Turning the wheel down once
// more at the bottom leaves it.
func (m *Model) wheelCopyMode(button tea.MouseButton) {
	switch button {
	case tea.MouseWheelUp:
		m.scrollOffset = min(m.scrollOffset+3, m.copySnapshot.ScrollbackLen())
	case tea.MouseWheelDown:
		if m.scrollOffset == 0 && !m.selActive {
			m.leaveCopyMode()
			return
		}
		m.scrollOffset = max(m.scrollOffset-3, 0)
	}
}

// copyPoint returns the column and the line, counted from the oldest one in the
// history, of the character closest to a point on the screen.
func (m *Model) copyPoint(x, y int) geometry.Point {
	snap := m.copySnapshot
	at := localMouse(tea.Mouse{X: x, Y: y}, m.terminalArea(snap.WindowID))
	line := snap.ScrollbackLen() - m.scrollOffset + at.Y
	return geometry.Point{X: charColumn(snap.Line(line), min(at.X, snap.Width-1)), Y: line}
}

// startSelection starts selecting text with the mouse.
func (m *Model) startSelection(x, y int) {
	m.selStart = m.copyPoint(x, y)
	m.selActive = true
	m.selDragging = true
	m.dragSelection(x, y)
}

func (m *Model) dragSelection(x, y int) {
	m.selEnd = m.copyPoint(x, y)
	m.copyCursorX, m.copyCursorY = m.selEnd.X, m.selEnd.Y
}

func (m *Model) copySnapshotForWindow(windowID string) *CopySnapshot {
	if m.copySnapshot != nil && m.copySnapshot.WindowID == windowID {
		return m.copySnapshot
	}
	return nil
}

// ensureCursorVisible adjusts scrollOffset so the copy mode cursor is within the viewport.
func (m *Model) ensureCursorVisible(sbLen, contentH, maxScroll int) {
	row := absLineToContentRow(m.copyCursorY, m.scrollOffset, sbLen, contentH)
	if row < 0 {
		// Cursor is above viewport — scroll up
		// Set scroll so cursor is at row 0
		if m.copyCursorY < sbLen {
			m.scrollOffset = sbLen - m.copyCursorY
		} else {
			m.scrollOffset = 0
		}
	} else if row >= contentH {
		// Cursor is below viewport — scroll down
		diff := row - contentH + 1
		m.scrollOffset -= diff
	}
	if m.scrollOffset > maxScroll {
		m.scrollOffset = maxScroll
	}
	if m.scrollOffset < 0 {
		m.scrollOffset = 0
	}
}
