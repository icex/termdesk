package app

import (
	"unicode/utf8"

	"github.com/icex/termdesk/internal/terminal"
)

// CopySnapshot holds a frozen view of scrollback and screen content for copy mode.
// Scrollback lines are stored by offset (0 = most recent).
type CopySnapshot struct {
	WindowID   string
	Scrollback [][]terminal.ScreenCell
	Screen     [][]terminal.ScreenCell
	Width      int
	Height     int

	term *terminal.Terminal
}

func captureCopySnapshot(windowID string, term *terminal.Terminal) *CopySnapshot {
	if term == nil {
		return nil
	}
	sbLen := term.ScrollbackLen()
	scrollback := make([][]terminal.ScreenCell, sbLen)
	for offset := 0; offset < sbLen; offset++ {
		scrollback[offset] = term.ScrollbackLine(offset)
	}
	screen, w, h := term.SnapshotScreen()
	if screen == nil {
		w = term.Width()
		h = term.Height()
		screen = make([][]terminal.ScreenCell, h)
		for y := 0; y < h; y++ {
			row := make([]terminal.ScreenCell, w)
			for x := 0; x < w; x++ {
				if cell := term.CellAt(x, y); cell != nil {
					row[x] = terminal.ScreenCell{
						Content: cell.Content,
						Attrs:   terminal.Attrs(cell.Style),
						Fg:      cell.Style.Fg,
						Bg:      cell.Style.Bg,
						Width:   int8(cell.Width),
					}
				}
			}
			screen[y] = row
		}
	}

	return &CopySnapshot{
		WindowID:   windowID,
		Scrollback: scrollback,
		Screen:     screen,
		Width:      w,
		Height:     h,
		term:       term,
	}
}

func (s *CopySnapshot) ScrollbackLen() int {
	if s == nil {
		return 0
	}
	return len(s.Scrollback)
}

func (s *CopySnapshot) ScrollbackLine(offset int) []terminal.ScreenCell {
	if s == nil || offset < 0 || offset >= len(s.Scrollback) {
		return nil
	}
	return s.Scrollback[offset]
}

// Line returns the cells of a line, counted from the oldest one in the history.
func (s *CopySnapshot) Line(y int) []terminal.ScreenCell {
	if y < s.ScrollbackLen() {
		return s.ScrollbackLine(s.ScrollbackLen() - 1 - y)
	}
	if y -= s.ScrollbackLen(); y < len(s.Screen) {
		return s.Screen[y]
	}
	return nil
}

// textIndex returns the position in the text of a line, as cellsToString
// returns it, of the character in a column. The two differ after wide and
// combined characters.
func textIndex(cells []terminal.ScreenCell, col int) int {
	col = charColumn(cells, col)
	index := max(col-len(cells), 0)
	for _, cell := range cells[:min(col, len(cells))] {
		if cell.Width != 0 {
			index += max(utf8.RuneCountInString(cell.Content), 1)
		}
	}
	return index
}

// textColumn is the reverse of textIndex.
func textColumn(cells []terminal.ScreenCell, index int) int {
	for col, cell := range cells {
		if cell.Width != 0 {
			if index -= max(utf8.RuneCountInString(cell.Content), 1); index < 0 {
				return col
			}
		}
	}
	return len(cells) + index
}

// charColumn returns the first column of the character that covers a column.
func charColumn(cells []terminal.ScreenCell, col int) int {
	for col > 0 && col < len(cells) && cells[col].Width == 0 {
		col--
	}
	return col
}
