// Package vtfix adapts the cvt emulator to a multiplexer: it corrects sequences
// the emulator gets wrong and overrides those whose answer depends on the host.
package vtfix

import (
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"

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
	// Keys records who uses an extended keyboard encoding; Foreground returns
	// the process group that owns the terminal now.
	Keys       *KeyOwners
	Foreground func() int
	// OtherKeys is called when the program sets the level of modifyOtherKeys,
	// which SendKey needs.
	OtherKeys func(level int)
	// EraseSaved is called when the program erases the scrollback.
	EraseSaved func()
}

// Install registers the overrides. Call it before the first Write. The output of a
// program must pass ControlsFirst and WholeCharacters as well: no handler can correct
// the parser.
func Install(emu *cvt.SafeEmulator, opts Options) {
	// Only the unlocked emulator may be used inside handlers.
	raw := emu.Emulator
	pendingWrap := private[bool](raw, "atPhantom")
	installRepeat(raw, pendingWrap)
	installWrap(raw, pendingWrap)
	installSync(raw, opts.SyncStart)
	installClearReports(raw, opts.ScreenClear)
	installGraphicsReports(raw, opts.Sixel)
	installStatusReport(raw)
	if opts.Keys != nil {
		opts.Keys.install(raw, opts.Foreground)
	}
	installOtherKeys(raw, opts.OtherKeys)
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

// installGraphicsReports stops the emulator from promising support for images
// that the host may not have; programs would send images that nobody can see.
// If the host has kitty graphics, the emulator never gets to see them.
func installGraphicsReports(raw *cvt.Emulator, sixel func() bool) {
	supported := func() bool { return sixel != nil && sixel() }

	raw.RegisterApcHandler(func(data []byte) bool { return len(data) > 0 && data[0] == 'G' })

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

// installStatusReport answers CSI 5 n ("are you ready?") like other terminals.
// The emulator sends the private form CSI ? 0 n, which programs don't expect.
func installStatusReport(raw *cvt.Emulator) {
	raw.RegisterCsiHandler('n', func(params ansi.Params) bool {
		if n, _, _ := params.Param(0, 0); n != 5 {
			return false
		}
		_, _ = raw.InputPipe().Write([]byte("\x1b[0n"))
		return true
	})
}

// KeyOwners remembers which process group turned an extended keyboard encoding
// on, for each screen and each level of its kitty flag stack, so that only what
// a dead program left behind is undone.
type KeyOwners struct {
	mu    sync.Mutex
	kitty [2][]int // main and alternate screen; the last entry owns the flags in effect
	other int      // modifyOtherKeys
}

const kittyLevels = 8 // like the emulator

func (o *KeyOwners) install(raw *cvt.Emulator, foreground func() int) {
	owner := func(on bool) int {
		if !on {
			return 0
		}
		return foreground()
	}
	watch := func(cmd int, f func(levels []int, params ansi.Params) []int) {
		raw.RegisterCsiHandler(cmd, func(params ansi.Params) bool {
			o.mu.Lock()
			defer o.mu.Unlock()
			levels := &o.kitty[0]
			if raw.IsAltScreen() {
				levels = &o.kitty[1]
			}
			if len(*levels) == 0 {
				*levels = []int{0}
			}
			*levels = f(*levels, params)
			return false
		})
	}
	// Termdesk only gets key presses from its host, so programs must not be
	// told that releases will follow.
	flags := func(params ansi.Params) int {
		n, _, ok := params.Param(0, 0)
		if ok && n&ansi.KittyReportEventTypes != 0 {
			params[0] &^= ansi.KittyReportEventTypes
			n &^= ansi.KittyReportEventTypes
		}
		return n
	}
	watch(ansi.Command('>', 0, 'u'), func(levels []int, params ansi.Params) []int {
		if len(levels) == kittyLevels {
			levels = levels[1:]
		}
		return append(levels, owner(flags(params) != 0))
	})
	watch(ansi.Command('=', 0, 'u'), func(levels []int, params ansi.Params) []int {
		n := flags(params)
		if mode, _, _ := params.Param(1, 1); mode == 1 || mode == 2 && n != 0 {
			levels[len(levels)-1] = owner(n != 0)
		}
		return levels
	})
	watch(ansi.Command('<', 0, 'u'), func(levels []int, params ansi.Params) []int {
		n, _, _ := params.Param(0, 1)
		if n = max(n, 1); n >= len(levels) {
			return []int{0}
		}
		return levels[:len(levels)-n]
	})
	raw.RegisterCsiHandler(ansi.Command('>', 0, 'm'), func(params ansi.Params) bool {
		if res, _, _ := params.Param(0, 4); res == 4 {
			level, _, _ := params.Param(1, 0)
			o.mu.Lock()
			o.other = owner(level != 0)
			o.mu.Unlock()
		}
		return false
	})
}

// Owners returns a copy of what o remembers, for SetOwners.
func (o *KeyOwners) Owners() (kitty [2][]int, other int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return [2][]int{slices.Clone(o.kitty[0]), slices.Clone(o.kitty[1])}, o.other
}

// SetOwners replaces what o remembers.
func (o *KeyOwners) SetOwners(kitty [2][]int, other int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.kitty, o.other = kitty, other
}

// Orphaned returns the sequence that undoes the encodings whose owner is gone
// on the current screen, or nothing.
func (o *KeyOwners) Orphaned(alt bool, gone func(pgid int) bool) string {
	o.mu.Lock()
	defer o.mu.Unlock()
	levels := o.kitty[0]
	if alt {
		levels = o.kitty[1]
	}
	n := 0
	for n < len(levels) && gone(levels[len(levels)-1-n]) {
		n++
	}
	var seq string
	if n > 0 {
		seq = "\x1b[<" + strconv.Itoa(n) + "u"
	}
	if gone(o.other) {
		seq += "\x1b[>4;0m"
	}
	return seq
}

// installOtherKeys reports the level of modifyOtherKeys.
func installOtherKeys(raw *cvt.Emulator, notify func(level int)) {
	if notify == nil {
		return
	}
	watch := func(params ansi.Params) bool {
		resource, _, _ := params.Param(0, 4) // without parameters all are reset
		level, _, _ := params.Param(1, 0)
		if resource == 4 && level <= 2 {
			notify(level)
		}
		return false
	}
	raw.RegisterCsiHandler(ansi.Command('>', 0, 'm'), watch)
	raw.RegisterCsiHandler(ansi.Command('>', 0, 'n'), watch)
	raw.RegisterCsiHandler(ansi.Command(0, '!', 'p'), watch)
	raw.RegisterEscHandler('c', func() bool { return watch(nil) })
}

// SendKey sends a key press to the program. otherKeys is the current level of
// modifyOtherKeys.
func SendKey(emu interface{ SendKey(uv.KeyEvent) }, key uv.Key, otherKeys int) {
	if legacy := legacyKey(key, otherKeys); legacy != key {
		var kitty kittyProbe
		if emu.SendKey(&kitty); !kitty {
			key = legacy
		}
	}
	emu.SendKey(uv.KeyPressEvent(key))
}

// legacyKey leaves out the modifiers that xterm ignores because the legacy
// encoding cannot express them. The emulator would send nothing at all.
func legacyKey(key uv.Key, otherKeys int) uv.Key {
	mod := key.Mod & (uv.ModShift | uv.ModAlt | uv.ModCtrl)
	if otherKeys == 2 || otherKeys == 1 && key.Code == uv.KeyTab && mod == uv.ModCtrl {
		return key // modifyOtherKeys expresses them
	}
	switch key.Code {
	case uv.KeyTab:
		key.Mod &^= uv.ModCtrl
	case uv.KeySpace:
		key.Mod &^= uv.ModShift
	case uv.KeyEscape:
		key.Mod &^= uv.ModShift | uv.ModCtrl
	case uv.KeyBackspace:
		key.Mod &^= uv.ModShift
		if mod&uv.ModCtrl != 0 {
			key.Code = 'h' // the same character, also with Alt
		}
	default:
		// Other shifted characters depend on the keyboard layout.
		if upper := unicode.ToUpper(key.Code); mod == uv.ModShift|uv.ModAlt && unicode.IsUpper(upper) {
			key.Code = upper
			key.Mod &^= uv.ModShift
		}
	}
	return key
}

// kittyProbe is a key event that sends nothing, but finds out whether the kitty
// keyboard protocol is on: the emulator only asks for its key then.
type kittyProbe bool

func (p *kittyProbe) Key() uv.Key    { *p = true; return uv.Key{} }
func (p *kittyProbe) String() string { return "" }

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
