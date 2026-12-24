package terminal

import (
	"slices"
	"strings"

	"charm.land/cvt"
	uv "github.com/charmbracelet/ultraviolet"
)

// colorFill is the colored space behind the text of a row, such as the rest of
// a line in a diff. The emulator takes it for erased and drops it when it wraps
// the screen to a new size. Meanwhile, the last character of the row keeps it as
// its underline color, which moves with the character but does not move the text.
type colorFill struct {
	last   uv.Cell // the character as it was
	blanks uv.Line
	toEdge bool // goes on up to the right edge, wherever that is
}

func (*colorFill) RGBA() (r, g, b, a uint32) { return 0, 0, 0, 0 }

// isErased is how the emulator tells erased cells from text.
func isErased(c *uv.Cell) bool {
	s := &c.Style
	return (c.Content == " " && c.Width == 1 || c.Content == "" && c.Width == 0) &&
		s.Fg == nil && s.UnderlineColor == nil && s.Attrs == 0 && s.Underline == uv.UnderlineNone && c.Link == uv.Link{}
}

// attachFills attaches the colored space of every row to its last character.
func attachFills(emu *cvt.SafeEmulator) {
	raw := emu.Emulator
	if raw.IsAltScreen() {
		return // not wrapped again
	}
	cols, rows := raw.Width(), raw.Height()
	inText := false
	for y := rows - 1; y >= 0; y-- {
		text, colored := -1, -1 // the last cells
		for x := cols - 1; x >= 0 && text < 0; x-- {
			switch c := raw.CellAt(x, y); {
			case !isErased(c):
				text = x
			case c.Style.Bg != nil:
				colored = max(colored, x)
			}
		}
		// Attaching to an empty row makes it count as text. That is only right
		// above the end of the text, which the cursor is part of.
		inText = inText || text >= 0 || y == raw.CursorPosition().Y
		if colored < 0 || !inText {
			continue
		}
		// Of a row that goes on in the next one, the emulator keeps everything.
		if y < rows-1 && !strings.Contains(raw.Text(uv.Pos(cols-1, y), uv.Pos(0, y+1)), "\n") {
			continue
		}
		text = max(text, 0)
		last := raw.CellAt(text, y).Clone()
		fill := &colorFill{last: *last, toEdge: colored == cols-1}
		for x := text + max(last.Width, 1); x <= colored; x++ {
			fill.blanks = append(fill.blanks, *raw.CellAt(x, y))
		}
		last.Style.UnderlineColor = fill
		emu.SetCell(text, y, last)
	}
}

// detachFills puts the fill of a row back in place. The row ends with it.
func detachFills(row uv.Line, cols int) uv.Line {
	for x := range row {
		fill, ok := row[x].Style.UnderlineColor.(*colorFill)
		if !ok {
			continue
		}
		end := min(x+max(fill.last.Width, 1), len(row))
		row = slices.Concat(row[:end], fill.blanks)
		row[x] = fill.last
		for fill.toEdge && len(row) < cols {
			row = append(row, row[len(row)-1])
		}
		return row[:min(len(row), cols)]
	}
	return row
}
