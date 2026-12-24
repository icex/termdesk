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
}

func newScrollEmulator(native *cvt.SafeEmulator, onScroll func(uv.Line, int)) *scrollEmulator {
	e := &scrollEmulator{SafeEmulator: native, cols: native.Width()}
	native.SetScrollbackSink(func(line uv.Line) {
		if !e.muted {
			onScroll(line, e.cols)
		}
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
	// Lines that scroll off during the resize are wrapped at the new width.
	e.cols = w
	e.SafeEmulator.Resize(w, h)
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
