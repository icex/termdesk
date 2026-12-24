// Package vtfix adapts the cvt emulator to a multiplexer: it corrects sequences
// the emulator gets wrong and overrides those whose answer depends on the host.
package vtfix

import (
	"slices"
	"strconv"
	"strings"

	"charm.land/cvt"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

// can (CAN) returns the parser to its ground state. Handlers run while the
// parser is still inside the sequence, so a nested write must start with it.
const can = 0x18

// Options connects the overrides to the terminal that owns the emulator. The
// functions run inside Write with the emulator lock held, so they must not
// call back into the emulator. Any of them may be nil.
type Options struct {
	// SyncStart is called when the program begins a synchronized frame.
	SyncStart func()
	// ScreenClear is called when the program clears the main or the alternate
	// screen. Images are not part of the emulator's cells.
	ScreenClear func(alt bool)
	// Sixel reports whether the host can show sixel images.
	Sixel func() bool
	// KeyEncoding is called when the program turns an extended keyboard
	// encoding on, or restores the previous one.
	KeyEncoding func(on bool)
	// EraseSaved is called when the program erases the scrollback.
	EraseSaved func()
}

// Install registers the overrides. Call it before the first Write.
func Install(emu *cvt.SafeEmulator, opts Options) {
	// Only the unlocked emulator may be used inside handlers.
	raw := emu.Emulator
	installRepeat(raw)
	installSync(raw, opts.SyncStart)
	installClearReports(raw, opts.ScreenClear)
	installGraphicsReports(raw, opts.Sixel)
	installKeyEncoding(raw, opts.KeyEncoding)
	installEraseSaved(raw, opts.EraseSaved)
}

// installSync keeps the emulator from freezing its getters during synchronized
// output. It would return the previous frame from CellAt and CursorPosition,
// which misplaces images and breaks REP. Termdesk holds back frames itself.
// Resetting the mode needs no override: the emulator still reports it.
func installSync(raw *cvt.Emulator, start func()) {
	raw.RegisterCsiHandler(ansi.Command('?', 0, 'h'), func(params ansi.Params) bool {
		var others []string
		found := false
		for _, p := range params {
			switch mode := p.Param(-1); mode {
			case -1:
			case ansi.ModeSynchronizedOutput.Mode():
				found = true
			default:
				others = append(others, strconv.Itoa(mode))
			}
		}
		if !found {
			return false
		}
		if len(others) > 0 {
			_, _ = raw.Write([]byte("\x18\x1b[?" + strings.Join(others, ";") + "h"))
		}
		if start != nil {
			start()
		}
		return true
	})
}

// installClearReports reports screen clears (CSI 2 J, CSI 3 J) and full resets
// (ESC c). The emulator still does the clearing.
func installClearReports(raw *cvt.Emulator, notify func(alt bool)) {
	if notify == nil {
		return
	}
	raw.RegisterCsiHandler('J', func(params ansi.Params) bool {
		if n, _, _ := params.Param(0, 0); n == 2 || n == 3 {
			notify(raw.IsAltScreen())
		}
		return false
	})
	raw.RegisterEscHandler('c', func() bool {
		notify(false)
		notify(true)
		return false
	})
}

// installGraphicsReports stops the emulator from promising sixel support the
// host may not have; programs would send images that nobody can see.
func installGraphicsReports(raw *cvt.Emulator, sixel func() bool) {
	supported := func() bool { return sixel != nil && sixel() }

	raw.RegisterCsiHandler('c', func(params ansi.Params) bool {
		if n, _, _ := params.Param(0, 0); n != 0 {
			return false
		}
		attrs := []int{62, 1} // VT220, 132 columns
		if supported() {
			attrs = append(attrs, 4)
		}
		attrs = append(attrs, 22, 28, 52) // color, rectangular editing, clipboard
		_, _ = raw.InputPipe().Write([]byte(ansi.PrimaryDeviceAttributes(attrs...)))
		return true
	})

	raw.RegisterCsiHandler(ansi.Command('?', 0, 'S'), func(params ansi.Params) bool {
		if supported() {
			return false
		}
		item, _, _ := params.Param(0, 0)
		_, _ = raw.InputPipe().Write([]byte("\x1b[?" + strconv.Itoa(item) + ";1S")) // unknown item
		return true
	})
}

// installKeyEncoding reports use of the kitty keyboard protocol and xterm's
// modifyOtherKeys. The emulator still handles the sequences.
func installKeyEncoding(raw *cvt.Emulator, notify func(on bool)) {
	if notify == nil {
		return
	}
	watch := func(cmd int, on func(ansi.Params) bool) {
		raw.RegisterCsiHandler(cmd, func(params ansi.Params) bool {
			notify(on(params))
			return false
		})
	}
	flags := func(params ansi.Params) bool {
		n, _, _ := params.Param(0, 0)
		return n != 0
	}
	watch(ansi.Command('>', 0, 'u'), flags)
	watch(ansi.Command('=', 0, 'u'), flags)
	watch(ansi.Command('<', 0, 'u'), func(ansi.Params) bool { return false })
	watch(ansi.Command('>', 0, 'm'), func(params ansi.Params) bool {
		level, _, _ := params.Param(1, 0)
		return level != 0
	})
}

// installEraseSaved reports CSI 3 J, which only erases the emulator's own
// scrollback. The emulator also saves the screen when CSI 2 J erases it. Older
// versions of clear send that one last, so swap them unless something was
// printed in between, or the screen would come back as scrollback.
func installEraseSaved(raw *cvt.Emulator, notify func()) {
	if notify == nil {
		return
	}
	erased := false
	raw.RegisterCsiHandler('J', func(params ansi.Params) bool {
		switch n, _, _ := params.Param(0, 0); n {
		case 2:
			changed := func(l *uv.LineData) bool { return l != nil }
			if erased && !slices.ContainsFunc(raw.Touched(), changed) {
				erased = false
				_, _ = raw.Write([]byte("\x18\x1b[2J\x1b[3J"))
				return true
			}
		case 3:
			notify()
			erased = true
			clear(raw.Touched())
		}
		return false
	})
}

// ResetKeyEncoding returns the keyboard to its legacy encoding.
const ResetKeyEncoding = "\x1b[<99u\x1b[>4;0m"
