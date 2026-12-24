package terminal

import (
	"image/color"
	"strings"

	uv "github.com/charmbracelet/ultraviolet"
)

// historyLine is a scrollback line in compact form: its text and 48 bytes per
// change of style, where a ScreenCell takes 56 bytes per column. It never
// changes, so readers can share it.
type historyLine struct {
	text string // the contents of all cells
	runs []cellRun
	cols int // the ones after the last run are blank
}

// cellRun is a sequence of characters with the same style and size.
type cellRun struct {
	fg, bg color.Color
	count  int32
	bytes  int32 // of text per character
	attrs  uint8
	width  int8
	cols   int8 // a wide character is followed by empty cells
}

func compactLine(line uv.Line, cols int) historyLine {
	line = line[:min(len(line), cols)]
	var textBuf [256]byte
	var runBuf [8]cellRun
	text, runs := textBuf[:0], runBuf[:0]
	for x := 0; x < len(line); {
		c := &line[x]
		r := cellRun{
			fg: c.Style.Fg, bg: c.Style.Bg, attrs: Attrs(c.Style),
			count: 1, bytes: int32(len(c.Content)), width: int8(c.Width), cols: 1,
		}
		for x++; r.cols < r.width && x < len(line) && isEmptyCell(&line[x]); x++ {
			r.cols++
		}
		text = append(text, c.Content...)
		if n := len(runs); n > 0 {
			last := &runs[n-1]
			r.count = last.count
			if r == *last {
				last.count++
				continue
			}
			r.count = 1
		}
		runs = append(runs, r)
	}
	return historyLine{text: string(text), runs: append([]cellRun(nil), runs...), cols: cols}
}

func isEmptyCell(c *uv.Cell) bool {
	return c.Content == "" && c.Width == 0 && c.Style.Fg == nil && c.Style.Bg == nil && Attrs(c.Style) == 0
}

func (l historyLine) cells() []ScreenCell {
	cells := make([]ScreenCell, l.cols)
	x, text := 0, l.text
	for _, r := range l.runs {
		c := ScreenCell{Fg: r.fg, Bg: r.bg, Attrs: r.attrs, Width: r.width}
		for range r.count {
			c.Content, text = text[:r.bytes], text[r.bytes:]
			cells[x] = c
			x += int(r.cols)
		}
	}
	for ; x < len(cells); x++ {
		cells[x] = ScreenCell{Content: " ", Width: 1}
	}
	return cells
}

// String returns the text of the line without blanks at the end.
func (l historyLine) String() string {
	var sb strings.Builder
	text := l.text
	for _, r := range l.runs {
		n := int(r.count * r.bytes)
		if n == 0 && r.width != 0 {
			sb.WriteString(strings.Repeat(" ", int(r.count)))
		}
		sb.WriteString(text[:n])
		text = text[n:]
	}
	return strings.TrimRight(sb.String(), " ")
}

// addHistory appends a line to the scrollback. The caller holds t.mu.
func (t *Terminal) addHistory(l historyLine) {
	if t.scrollHead == len(t.scrollRing) { // not full yet
		t.scrollRing = append(t.scrollRing, l)
	} else {
		t.scrollRing[t.scrollHead] = l
	}
	t.scrollHead = (t.scrollHead + 1) % t.scrollCap
	t.scrollLen = min(t.scrollLen+1, t.scrollCap)
	t.scrolled++
}

// clearHistory drops the scrollback. The caller holds t.mu.
func (t *Terminal) clearHistory() {
	t.scrollRing, t.scrollHead, t.scrollLen = nil, 0, 0
}
