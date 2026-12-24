package app

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/icex/termdesk/internal/terminal"
	"github.com/icex/termdesk/pkg/geometry"
)

// mouseToAbsLine converts a content-area row to an absolute line number.
// absLine 0 = oldest scrollback line, scrollbackLen = emulator row 0.
func mouseToAbsLine(contentRow, scrollOffset, scrollbackLen, contentH int) int {
	scrollLines := scrollOffset
	if scrollLines > contentH {
		scrollLines = contentH
	}
	if contentRow < scrollLines {
		// In scrollback region: row 0 shows scrollback[scrollOffset-1]
		return scrollbackLen - scrollOffset + contentRow
	}
	// In emulator region
	emuRow := contentRow - scrollLines
	return scrollbackLen + emuRow
}

// absLineToContentRow converts an absolute line to a content-area row (-1 if not visible).
func absLineToContentRow(absLine, scrollOffset, scrollbackLen, contentH int) int {
	scrollLines := scrollOffset
	if scrollLines > contentH {
		scrollLines = contentH
	}
	if absLine < scrollbackLen {
		// Scrollback line
		sbOffset := scrollbackLen - 1 - absLine // offset from most recent
		if sbOffset < scrollOffset && sbOffset >= scrollOffset-scrollLines {
			return scrollLines - 1 - (sbOffset - (scrollOffset - scrollLines))
		}
		// Simpler: the visible scrollback range is absLine in [scrollbackLen-scrollOffset, scrollbackLen-scrollOffset+scrollLines-1]
		row := absLine - (scrollbackLen - scrollOffset)
		if row >= 0 && row < scrollLines {
			return row
		}
		return -1
	}
	// Emulator line
	emuRow := absLine - scrollbackLen
	row := scrollLines + emuRow
	if row >= 0 && row < contentH {
		return row
	}
	return -1
}

// extractSelText extracts text from the terminal between two selection points.
func extractSelText(term *terminal.Terminal, start, end geometry.Point) string {
	return extractSelTextWithSnapshot(term, nil, start, end)
}

func extractSelTextWithSnapshot(term *terminal.Terminal, snap *CopySnapshot, start, end geometry.Point) string {
	if snap == nil {
		snap = captureCopySnapshot("", term)
	}
	if start.Y > end.Y || (start.Y == end.Y && start.X > end.X) {
		start, end = end, start
	}
	var lines []string
	for y := max(start.Y, 0); y <= end.Y && y < snap.ScrollbackLen()+snap.Height; y++ {
		cells := snap.Line(y)
		from, to := 0, min(snap.Width, len(cells))
		if y == end.Y {
			to = min(end.X+1, to)
		}
		if y == start.Y {
			from = min(max(start.X, 0), to)
		}
		lines = append(lines, cellsToString(cells[from:to]))
	}
	return strings.Join(lines, "\n")
}

// copySelection copies the text selected in copy mode.
func (m *Model) copySelection() tea.Cmd {
	snap := m.copySnapshot
	if !m.selActive || snap == nil {
		return nil
	}
	text := extractSelTextWithSnapshot(snap.term, snap, m.selStart, m.selEnd)
	m.clipboard.Copy(text)
	return osc52SetCmd(text)
}

// osc52SetCmd returns a tea.Cmd that copies text to the host system clipboard
// via OSC 52. Routed through tea.SetClipboard so the sequence is serialized
// with BT v2's frame output instead of racing with it on stdout.
//
// The outer terminal must accept OSC 52 writes — iTerm2 gates this behind
// Preferences → General → Selection → "Applications in terminal may access
// clipboard" (off by default). Terminal.app does not support OSC 52 at all.
func osc52SetCmd(text string) tea.Cmd {
	if text == "" {
		return nil
	}
	return tea.SetClipboard(text)
}
