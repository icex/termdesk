package vtfix

import (
	"strings"
	"testing"

	"charm.land/cvt"
)

// Once the last column is written, the cursor waits there and the next character
// goes to the next row, unless a sequence ends that. The tests write an x after the
// output. The expected screens are those of xterm.
const (
	full = "abcdefghij" // fills a row
	wide = "abcdefgh界"

	sideMargins = "\x1b[?69h\x1b[1;5s\x1b[2;6Hfghij" // the cursor is right of them
)

type wrapTest struct{ name, output, want string }

func testWrap(t *testing.T, before string, tests []wrapTest) {
	t.Helper()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			emu := cvt.NewSafeEmulator(10, 4)
			Install(emu, Options{EraseSaved: func() {}})
			if _, err := emu.Write([]byte(before + tt.output + "x")); err != nil {
				t.Fatal(err)
			}
			if got := strings.TrimRight(emu.String(), "\n"); got != tt.want {
				t.Errorf("%q\ngot  %q\nwant %q", before+tt.output, got, tt.want)
			}
		})
	}
}

func TestWrapEnds(t *testing.T) {
	tests := []wrapTest{
		{"insert line", full + "\x1b[L", "x\n" + full},
		{"insert lines", full + "\x1b[2L", "x\n\n" + full},
		{"insert 0 lines", full + "\x1b[0L", "x\n" + full},
		{"delete line", "\r\nnext\x1b[H" + full + "\x1b[M", "xext"},
		{"delete 0 lines", "\r\nnext\x1b[H" + full + "\x1b[0M", "xext"},
		{"insert character", full + "\x1b[@", "abcdefghix"},
		{"delete character", full + "\x1b[P", "abcdefghix"},
		{"erase character", full + "\x1b[X", "abcdefghix"},
		{"erase to the right", full + "\x1b[K", "abcdefghix"},
		{"erase to the left", full + "\x1b[1K", "         x"},
		{"erase the row", full + "\x1b[2K", "         x"},
		{"erase below", "\r\nnext\x1b[H" + full + "\x1b[J", "abcdefghix"},
		{"erase above", "first\r\n" + full + "\x1b[1J", "\n         x"},
		{"erase the screen", "first\r\n" + full + "\x1b[2J", "\n         x"},
		{"erase the history and the screen", full + "\x1b[3J\x1b[2J", "         x"},
		{"erase what is not protected", full + "\x1b[?K", "abcdefghix"},
		{"erase what is not protected below", full + "\x1b[?J", "abcdefghix"},
		{"reverse index", "first\r\n" + full + "\x1bM", "first    x\n" + full},
		{"reverse index in the first row", full + "\x1bM", "         x\n" + full},
		{"back index", full + "\x1b6", "abcdefghxj"},
		{"alignment test", full + "\x1b#8", "xEEEEEEEEE" + strings.Repeat("\nEEEEEEEEEE", 3)},
		{"backspace", full + "\b", "abcdefghxj"},
		{"line feed", full + "\n", full + "\n         x"},
		{"cursor up", "first\r\n" + full + "\x1b[A", "first    x\n" + full},
		{"cursor to the column", full + "\x1b[10G", "abcdefghix"},
		{"tab back, erase to the right", full + "\x1b[Z\x1b[K", "abcdefghx"},
		{"tab back, erase the row", full + "\x1b[Z\x1b[2K", "        x"},

		{"wide, insert line", wide + "\x1b[L", "x\n" + wide},
		{"wide, delete line", wide + "\x1b[M", "x"},
		{"wide, insert character", wide + "\x1b[@", "abcdefgh x"},
		{"wide, delete character", wide + "\x1b[P", "abcdefgh x"},
		{"wide, erase character", wide + "\x1b[X", "abcdefgh x"},
		{"wide, erase to the right", wide + "\x1b[K", "abcdefgh x"},
		{"wide, erase to the left", wide + "\x1b[1K", "         x"},
		{"wide, erase the row", wide + "\x1b[2K", "         x"},
		{"wide, erase below", wide + "\x1b[J", "abcdefgh x"},
		{"wide, erase above", "first\r\n" + wide + "\x1b[1J", "\n         x"},
		{"wide, erase the screen", wide + "\x1b[2J", "         x"},
		{"wide, reverse index", "first\r\n" + wide + "\x1bM", "first    x\n" + wide},
		{"wide, reverse index below a wide one", wide + "\r\n" + wide + "\x1bM", "abcdefgh x\n" + wide},

		{"in a region, insert line", "\x1b[2;4r\x1b[2H" + full + "\x1b[L", "\nx\n" + full},
		{"in a region, insert lines", "\x1b[2;4r\x1b[2H" + full + "\x1b[2L", "\nx\n\n" + full},
		{"in a region, delete line", "\r\n\r\nnext\x1b[2;4r\x1b[2H" + full + "\x1b[M", "\nxext"},
		{"in a region, last row, insert line", "\x1b[2;3r\x1b[3H" + full + "\x1b[L", "\n\nx"},
		{"in a region, not at the end of a row", "\x1b[2;4r\x1b[2Habc\x1b[L", "\nx\nabc"},
		// Only inserting and deleting lines is bound to the rows between the margins.
		{"below the margins, insert character", "\x1b[1;2r\x1b[3H" + full + "\x1b[@", "\n\nabcdefghix"},
		{"below the margins, delete character", "\x1b[1;2r\x1b[3H" + full + "\x1b[P", "\n\nabcdefghix"},
		{"below the margins, erase the row", "\x1b[1;2r\x1b[3H" + full + "\x1b[2K", "\n\n         x"},
		{"right of the margins, erase to the right", sideMargins + "\x1b[K", "\n     fghix"},
		{"right of the margins, erase to the left", sideMargins + "\x1b[1K", "\n         x"},
		{"right of the margins, erase below", sideMargins + "\x1b[J", "\n     fghix"},
		{"right of the margins, reverse index", sideMargins + "\x1bM", "         x\n     fghij"},
		{"at the right margin, insert line", "\x1b[?69h\x1b[3;10s" + full + "\x1b[L", "abx\n  cdefghij"},
		{"at the right margin, delete line", "\x1b[?69h\x1b[3;10s" + full + "\x1b[M", "abx"},
		{"at the right margin, insert character", "\x1b[?69h\x1b[3;10s" + full + "\x1b[@", "abcdefghix"},
		{"at the right margin, delete character", "\x1b[?69h\x1b[3;10s" + full + "\x1b[P", "abcdefghix"},
	}
	t.Run("main screen", func(t *testing.T) { testWrap(t, "", tests) })
	t.Run("alternate screen", func(t *testing.T) { testWrap(t, "\x1b[?1049h", tests) })
	t.Run("without wrapping", func(t *testing.T) { testWrap(t, "\x1b[?7l", tests) })
	t.Run("wrapping again", func(t *testing.T) {
		testWrap(t, "", []wrapTest{{"erase the row", full + "\x1b[?7l\x1b[2K\x1b[?7h", "         x"}})
	})
}

func TestWrapStays(t *testing.T) {
	tests := []wrapTest{
		{"nothing", full, full + "\nx"},
		{"color", full + "\x1b[1;31m", full + "\nx"},
		{"tab", full + "\t", full + "\nx"},
		{"tab forward", full + "\x1b[I", full + "\nx"},
		{"tab back", full + "\x1b[Z", full + "\nx"},
		{"scroll up", "\r\n" + full + "\x1b[S", full + "\n\nx"},
		{"scroll down", full + "\x1b[T", "\nxbcdefghij"},
		{"scroll left", full + "\x1b[ @", "bcdefghij\nx"},
		{"scroll right", full + "\x1b[ A", " abcdefghi\nx"},
		{"insert column", full + "\x1b['}", "abcdefghi\nx"},
		{"delete column", full + "\x1b['~", "abcdefghi\nx"},
		{"forward index", full + "\x1b9", "bcdefghij\nx"},
		{"erase a rectangle", full + "\x1b[1;1;1;3$z", "   defghij\nx"},
		{"erase the history", full + "\x1b[3J", full + "\nx"},
		{"erase something unknown", full + "\x1b[5J\x1b[5K\x1b[?5J\x1b[?5K", full + "\nx"},
		{"save and restore the cursor", full + "\x1b7\x1b[H\x1b8", full + "\nx"},
		{"wrapping off and on", full + "\x1b[?7l\x1b[?7h", full + "\nx"},
		{"wide", wide, wide + "\nx"},

		{"below the margins, insert line", "\x1b[1;2r\x1b[3H" + full + "\x1b[L", "\n\n" + full + "\nx"},
		{"below the margins, delete line", "\x1b[1;2r\x1b[3H" + full + "\x1b[M", "\n\n" + full + "\nx"},
		{"left of the margins, insert character", "\x1b[?69h\x1b[5;10s\x1b[1;6Hfghij\x1b[2Z\x1b[@", "     fghij\nx"},
		{"left of the margins, delete character", "\x1b[?69h\x1b[5;10s\x1b[1;6Hfghij\x1b[2Z\x1b[P", "     fghij\nx"},
		{"right of the margins, insert line", sideMargins + "\x1b[L", "\n     fghij\nx"},
		{"right of the margins, delete line", sideMargins + "\x1b[M", "\n     fghij\nx"},
		{"right of the margins, insert character", sideMargins + "\x1b[@", "\n     fghij\nx"},
		{"right of the margins, delete character", sideMargins + "\x1b[P", "\n     fghij\nx"},

		{"repeat", full + "\x1b[2b", full + "\njjx"},
		{"repeat a line", "abcdefghi─\x1b[2b", "abcdefghi─\n──x"},
		{"repeat a wide character", wide + "\x1b[2b", wide + "\n界界x"},
	}
	t.Run("main screen", func(t *testing.T) { testWrap(t, "", tests) })
	t.Run("alternate screen", func(t *testing.T) { testWrap(t, "\x1b[?1049h", tests) })
	t.Run("back on the main screen", func(t *testing.T) {
		testWrap(t, "", []wrapTest{{"erase the row", full + "\x1b[?1049h" + full + "\x1b[2K\x1b[?1049l", full + "\nx"}})
	})
}

// An update of the emulator can rename its private fields. A test must tell then,
// but termdesk must go on without the corrections.
func TestPrivateFields(t *testing.T) {
	emu := cvt.NewEmulator(10, 4)
	screen := private[*cvt.Screen](emu, "scr")
	if private[bool](emu, "atPhantom") == nil || screen == nil || private[cvt.Cursor](*screen, "cur") == nil {
		t.Error("installWrap does not find the fields of the emulator")
	}
	if private[bool](emu, "unknown") != nil || private[int](emu, "atPhantom") != nil {
		t.Error("got a field that the emulator does not have")
	}

	installRepeat(emu, nil)
	installWrap(emu, nil)
	if _, err := emu.Write([]byte("abcdefghi─\x1b[b\x1b[K" + full + "\x1b[L\x1bMx")); err != nil {
		t.Error(err)
	}
}
