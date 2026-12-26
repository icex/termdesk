// Package handover holds what one build of termdesk passes to the next when a
// session restarts in place.
package handover

import (
	"image/color"
	"time"

	"github.com/charmbracelet/x/ansi"
)

// Version is the format of the state: the types in this package. Raise it when
// a build would misread the state of another one. A build that does not know the
// version is refused, and the session goes on with the old one.
const Version = 1

// Terminal is a terminal and the program in it.
type Terminal struct {
	Fd  int // of the PTY
	Pid int // of the program, which may have ended

	Cols, Rows int
	Emulator   Emulator

	History  []Line // the oldest first
	Scrolled int    // the number of lines that ever left the screen

	MouseMode  int // the number of the mode that is on
	MouseOwner int // the process group that turned it on
	// The process groups that turned on an extended encoding of the keys: for
	// each level of the kitty protocol, on both screens, and modifyOtherKeys.
	KittyOwners    [2][]int
	OtherKeysOwner int
	AppState       string    // what a bundled app wants to be restored
	Unfinished     []byte    // the end of the output, a sequence that goes on
	SkipImage      bool      // the output goes on with an image, or another string, that is too long
	Input          []byte    // for the program, which has not taken it yet
	PromptUntil    time.Time // when it is not Starting any more
}

// Emulator is the state of a terminal emulator.
type Emulator struct {
	Main, Alt Screen
	OnAlt     bool // the alternate screen is on

	Modes           []Mode
	OtherKeys       int // the level of modifyOtherKeys
	RectangleExtent bool
	SingleShift     int
	LastChar        rune
	TabStops        []int

	Icon, Title string
	Titles      []Title // the stack, the oldest first

	Palette                        map[int]Color
	Foreground, Background, Cursor Color

	Unfinished []byte // the start of a sequence, as far as it had no effect yet
}

// Screen is the main or the alternate screen.
type Screen struct {
	Cells []Cell // row by row
	// Lines tells for each row how it continues on the next one, and which marks
	// the shell set on it, in the bits that the emulator uses.
	Lines []uint8

	Top, Bottom, Left, Right int // of the scroll region, the ends exclusive

	Cursor     Cursor
	Saved      Cursor
	Shape      int // as in DECSCUSR
	Hidden     bool
	KittyFlags []int // the stack, the last ones are in effect
}

// Cursor is a position and how to write there.
type Cursor struct {
	X, Y     int
	Wrap     bool // the next character goes to the next row
	Style    Style
	Link     Link
	Charsets [4]byte // the final characters of their designations
	GL, GR   int
	Origin   bool
}

// Cell is a character on the screen. A wide one is followed by an empty Cell.
type Cell struct {
	Text  string
	Width int
	Style Style
	Link  Link
}

// Style is what SGR sets.
type Style struct {
	Fg, Bg, Line Color
	Underline    uint8 // as in SGR 4:n
	Attrs        uint8 // bits of ultraviolet
}

// Link is a hyperlink.
type Link struct{ URL, Params string }

// Mode is a terminal mode.
type Mode struct {
	Number  int
	Private bool // of DEC
	Set     bool
}

// Title is an entry of the title stack.
type Title struct {
	Icon, Title string
	Which       int // of the two to restore, in the bits that the emulator uses
}

// Line is a line of the scrollback.
type Line struct {
	Text string
	Runs []Run
	Cols int
}

// Run is a sequence of characters of a Line with the same style and size.
type Run struct {
	Fg, Bg       Color
	Attrs        uint8 // bits of the terminal package
	Count, Bytes int32
	Width, Cols  int8
}

// Color is a color as a program chooses it: none, from the palette or by its
// components.
type Color uint32

const (
	basic   Color = (iota + 1) << 24 // SGR 30 to 37 and 90 to 97
	indexed                          // SGR 38;5
	direct                           // SGR 38;2
)

// NewColor converts a color of the emulator.
func NewColor(c color.Color) Color {
	switch c := c.(type) {
	case nil:
		return 0
	case ansi.BasicColor:
		return basic | Color(c)
	case ansi.IndexedColor:
		return indexed | Color(c)
	}
	r, g, b, _ := c.RGBA()
	return direct | Color(r>>8<<16|g>>8<<8|b>>8)
}

// Color returns the color in the type that the emulator uses.
func (c Color) Color() color.Color {
	switch c &^ 0xffffff {
	case basic:
		return ansi.BasicColor(c)
	case indexed:
		return ansi.IndexedColor(c)
	case direct:
		return color.RGBA{R: uint8(c >> 16), G: uint8(c >> 8), B: uint8(c), A: 0xff}
	}
	return nil
}
