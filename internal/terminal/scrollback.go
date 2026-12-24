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
	writeMu sync.Mutex
	muted   bool // guarded by writeMu
}

func newScrollEmulator(native *cvt.SafeEmulator, onScroll func(uv.Line, int)) *scrollEmulator {
	e := &scrollEmulator{SafeEmulator: native}
	// The sink runs inside Write and Resize with the emulator locked, so it
	// reads the width from the unlocked emulator.
	native.SetScrollbackSink(func(line uv.Line) {
		if !e.muted {
			onScroll(line, native.Emulator.Width())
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
	e.SafeEmulator.Resize(w, h)
}
func (t *Terminal) appendScrolledLine(line uv.Line, width int) {
	cells := make([]ScreenCell, width)
	for i := range cells {
		cells[i] = ScreenCell{Content: " ", Width: 1}
		if i < len(line) {
			c := line[i]
			cells[i] = ScreenCell{Content: c.Content, Width: int8(c.Width), Fg: c.Style.Fg, Bg: c.Style.Bg, Attrs: c.Style.Attrs}
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	t.scrollRing[t.scrollHead] = cells
	t.scrollHead = (t.scrollHead + 1) % t.scrollCap
	if t.scrollLen < t.scrollCap {
		t.scrollLen++
	}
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
