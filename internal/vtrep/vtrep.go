// Package vtrep corrects the vt emulator's REP (CSI Ps b) handling.
//
// The emulator only remembers single-byte characters for REP, so "─" followed
// by CSI 9 b repeats whatever ASCII character was printed before the line.
package vtrep

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/vt"
)

// Install makes REP repeat multi-byte characters. Call it before the first Write.
func Install(emu *vt.SafeEmulator) {
	// Handlers run inside Write with the SafeEmulator lock held, so only the
	// unlocked Emulator may be used here.
	raw := emu.Emulator
	raw.RegisterCsiHandler('b', func(params ansi.Params) bool {
		content := previousContent(raw)
		if len(content) < 2 {
			return false // the built-in handler is correct for ASCII
		}
		n, _, _ := params.Param(0, 1)
		n = min(max(n, 1), raw.Width()*raw.Height())
		// The parser is still in its CSI state during dispatch; CAN returns it
		// to ground so the nested write is parsed as text.
		_, _ = raw.Write([]byte("\x18" + strings.Repeat(content, n)))
		return true
	})
}

// previousContent returns the character left of the cursor, stepping over the
// continuation cell of a wide character. REP is only defined directly after a
// printed character, so that is the one to repeat.
func previousContent(emu *vt.Emulator) string {
	pos := emu.CursorPosition()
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
