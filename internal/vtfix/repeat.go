package vtfix

import (
	"charm.land/cvt"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

// maxClusterBytes bounds the repeated character. Child output can attach any
// number of combining marks to one cell, and REP would copy them across the
// whole screen. Real emoji sequences are well below this.
const maxClusterBytes = 64

// installRepeat makes REP (CSI Ps b) repeat multi-byte characters. The emulator
// only remembers single-byte ones, so "─" followed by CSI 9 b would repeat
// whatever ASCII character was printed before the line.
func installRepeat(raw *cvt.Emulator, pendingWrap *bool) {
	raw.RegisterCsiHandler('b', func(params ansi.Params) bool {
		end := raw.CursorPosition()
		if pendingWrap != nil && *pendingWrap {
			end.X++ // the cursor is still on the character
		}
		content := previousContent(raw, end)
		if len(content) < 2 {
			return false // the built-in handler is correct for ASCII
		}
		if len(content) > maxClusterBytes {
			return true
		}
		n, _, _ := params.Param(0, 1)
		n = min(max(n, 1), raw.Width()*raw.Height())
		_, _ = raw.Write([]byte{can})
		// One write per repeat keeps the emulator's grapheme buffer small.
		data := []byte(content)
		for range n {
			_, _ = raw.Write(data)
		}
		return true
	})
}

// previousContent returns the character left of pos, stepping over the
// continuation cell of a wide character. REP is only defined directly after a
// printed character, so that is the one to repeat.
func previousContent(emu *cvt.Emulator, pos uv.Position) string {
	for x := pos.X - 1; x >= 0 && x >= pos.X-2; x-- {
		cell := emu.CellAt(x, pos.Y)
		if cell == nil {
			return ""
		}
		if cell.Width > 0 {
			return cell.Content
		}
	}
	return ""
}
