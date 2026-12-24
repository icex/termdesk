package terminal

import (
	"strings"
	"sync"

	"charm.land/cvt"
	uv "github.com/charmbracelet/ultraviolet"
)

// scrollEmulator hands lines that scroll off the screen to our history ring.
// The extra mutex lets Restore mute that while it clears the screen.
type scrollEmulator struct {
	*cvt.SafeEmulator
	writeMu sync.Mutex // guards the fields below
	muted   bool
	cols    int
	resized bool // being resized
}

func newScrollEmulator(native *cvt.SafeEmulator, onScroll func(uv.Line, int)) *scrollEmulator {
	e := &scrollEmulator{SafeEmulator: native, cols: native.Width()}
	native.SetScrollbackSink(func(line uv.Line) {
		if e.muted {
			return
		}
		if e.resized {
			line = detachFills(line, e.cols)
		}
		onScroll(line, e.cols)
	})
	return e
}

func (e *scrollEmulator) Write(data []byte) (int, error) {
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	return e.SafeEmulator.Write(data)
}
func (e *scrollEmulator) Resize(w, h int) {
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	attachFills(e.SafeEmulator)
	// Lines that scroll off during the resize are wrapped at the new width.
	e.cols, e.resized = w, true
	e.SafeEmulator.Resize(w, h)
	e.resized = false
	raw := e.SafeEmulator.Emulator
	row := make(uv.Line, raw.Width())
	for y := range raw.Height() {
		for x := range row {
			row[x] = *raw.CellAt(x, y)
		}
		for x, c := range detachFills(row, len(row)) {
			if c != row[x] {
				e.SetCell(x, y, &c)
			}
		}
	}
}
func (t *Terminal) appendScrolledLine(line uv.Line, width int) {
	l := compactLine(line, width)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	t.addHistory(l)
	t.scrollWidth = width
}

// Restore replaces the screen with data. Only what data scrolls off the screen
// goes into the history, not what was on it before.
func (e *scrollEmulator) Restore(data []byte) {
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	e.muted = true
	e.SafeEmulator.Write([]byte("\x1b[2J\x1b[H"))
	e.muted = false
	e.SafeEmulator.Write(data)
}

// TextLines reads cells while the adapter excludes every screen writer. Unlike
// SafeEmulator.CellAt, it needs neither per-cell locks nor cloned styled cells.
func (e *scrollEmulator) TextLines() []string {
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	raw := e.SafeEmulator.Emulator
	w, h := raw.Width(), raw.Height()
	lines := make([]string, h)
	for y := 0; y < h; y++ {
		var line strings.Builder
		line.Grow(w)
		for x := 0; x < w; x++ {
			c := raw.CellAt(x, y)
			if c == nil {
				line.WriteByte(' ')
			} else if c.Width != 0 {
				if c.Content == "" {
					line.WriteByte(' ')
				} else {
					line.WriteString(c.Content)
				}
			}
		}
		lines[y] = strings.TrimRight(line.String(), " ")
	}
	return lines
}
func (e *scrollEmulator) Close() error {
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	return e.SafeEmulator.Close()
}
