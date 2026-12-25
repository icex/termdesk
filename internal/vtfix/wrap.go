package vtfix

import (
	"reflect"
	"unsafe"

	"charm.land/cvt"
	"github.com/charmbracelet/x/ansi"
)

// private returns a private field of a struct, or nil if this version of the
// emulator has none with that name and type.
func private[T any](s any, name string) *T {
	f := reflect.ValueOf(s).Elem().FieldByName(name)
	if !f.IsValid() || f.Type() != reflect.TypeFor[T]() {
		return nil
	}
	return (*T)(unsafe.Pointer(f.UnsafeAddr()))
}

// installWrap ends the pending wrap where xterm does. Once the last column of a
// row is written, the cursor waits there, and the next character goes to the next
// row unless a sequence moves the cursor or changes the row first. The emulator
// overlooks most of those that insert, delete or erase, and ESC M.
func installWrap(raw *cvt.Emulator, pendingWrap *bool) {
	screen := private[*cvt.Screen](raw, "scr") // the main or the alternate one
	if pendingWrap == nil || screen == nil {
		return
	}
	endIf := func(ends func(s *cvt.Screen, n int) bool) cvt.CsiHandler {
		return func(params ansi.Params) bool {
			if n, _, _ := params.Param(0, 0); *pendingWrap && ends(*screen, n) {
				*pendingWrap = false
				toLastColumn(*screen)
			}
			return false // the emulator does the rest, except for CSI ? J and CSI ? K, which it ignores
		}
	}
	always := endIf(func(*cvt.Screen, int) bool { return true })
	erase := endIf(func(_ *cvt.Screen, n int) bool { return n <= 2 }) // CSI 3 J leaves the screen alone
	characters := endIf(func(s *cvt.Screen, _ int) bool {
		x, _ := s.CursorPosition()
		return x >= s.ScrollRegion().Min.X && x < s.ScrollRegion().Max.X // they do nothing elsewhere
	})
	// The emulator would also move the cursor down by the top margin.
	lines := func(change func(s *cvt.Screen, n int) bool) cvt.CsiHandler {
		return func(params ansi.Params) bool {
			cursor := private[cvt.Cursor](*screen, "cur")
			if cursor == nil {
				return false
			}
			if n, _, _ := params.Param(0, 1); change(*screen, max(n, 1)) {
				*pendingWrap = false
				cursor.X = (*screen).ScrollRegion().Min.X
			}
			return true
		}
	}
	for cmd, handler := range map[int]cvt.CsiHandler{
		'@': characters, 'P': characters, 'X': always,
		'L': lines((*cvt.Screen).InsertLine), 'M': lines((*cvt.Screen).DeleteLine),
		'J': erase, 'K': erase, ansi.Command('?', 0, 'J'): erase, ansi.Command('?', 0, 'K'): erase,
	} {
		raw.RegisterCsiHandler(cmd, handler)
	}
	raw.RegisterEscHandler('M', func() bool { return always(nil) })
}

// toLastColumn puts the cursor on the second column of a wide character at the
// end of the row, where xterm has it. The emulator leaves it on the first one. For
// CSI X and CSI 0 K, which end the wrap without help, that is all there is to do.
func toLastColumn(s *cvt.Screen) {
	x, y := s.CursorPosition()
	cell, cursor := s.CellAt(x, y), private[cvt.Cursor](s, "cur")
	if cell != nil && cursor != nil && x+cell.Width == s.Width() {
		cursor.X = s.Width() - 1
	}
}
