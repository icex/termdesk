// Package vtstate reads the state of a terminal emulator and gives it to a new
// one, which then goes on as if it had seen the same output.
//
// The emulator keeps most of its state private. Capture reads the fields, which
// changes nothing, and fails if a new version of the emulator has others. Restore
// only sends sequences and sets cells, so that the new emulator cannot end up in a
// state that it does not expect.
package vtstate

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"unsafe"

	"charm.land/cvt"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/ansi/parser"
	"github.com/icex/termdesk/internal/handover"
)

// Capture returns the state of an emulator. Nothing may write to it meanwhile.
// Images are not part of the state.
func Capture(emu *cvt.Emulator) (handover.Emulator, error) {
	return capture(reflect.ValueOf(emu).Elem())
}

func explain(err *error) {
	if r := recover(); r != nil {
		*err = fmt.Errorf("unknown version of the terminal emulator: %v", r)
	}
}

// field returns a field that get can read, also a private one.
func field(v reflect.Value, name string) reflect.Value {
	f := v.FieldByName(name)
	if !f.IsValid() {
		panic(fmt.Sprintf("%v has no field %s", v.Type(), name))
	}
	return reflect.NewAt(f.Type(), unsafe.Pointer(f.UnsafeAddr())).Elem()
}

func get[T any](v reflect.Value, name string) T {
	f := field(v, name)
	x, ok := f.Interface().(T)
	if !ok && !(f.Kind() == reflect.Interface && f.IsNil()) {
		panic(fmt.Sprintf("%v.%s is a %v", v.Type(), name, f.Type()))
	}
	return x
}

func capture(e reflect.Value) (s handover.Emulator, err error) {
	defer explain(&err)

	screens := field(e, "scrs")
	mainScreen, altScreen := screens.Index(0), screens.Index(1)
	s.OnAlt = field(e, "scr").Pointer() == altScreen.Addr().Pointer()
	s.Main, s.Alt = captureScreen(mainScreen), captureScreen(altScreen)

	// These belong to the screen that is on.
	for _, c := range []*handover.Cursor{&s.Main.Cursor, &s.Alt.Cursor} {
		captureCharsets(e, c)
		c.Origin = get[bool](e, "originMode")
	}
	s.Main.Cursor.Wrap = get[bool](e, "atPhantom")
	if s.OnAlt {
		s.Alt.Cursor.Wrap = s.Main.Cursor.Wrap
		s.Main.Cursor.Wrap = get[bool](e, "mainPhantom")
	}
	// The emulator may forget to reset it when the cursor leaves the end of the
	// row, which is no reason to write the next character somewhere else.
	size := func(scr reflect.Value) uv.Rectangle { return get[*uv.RenderBuffer](scr, "buf").Bounds() }
	w := size(mainScreen).Dx()
	for _, c := range []*handover.Cursor{&s.Main.Cursor, &s.Main.Saved, &s.Alt.Cursor, &s.Alt.Saved} {
		c.Wrap = c.Wrap && c.X >= w-2
	}
	if !s.OnAlt {
		// Of the hidden screen, only this is left when it is shown again. The margins
		// are not if it has to change its size then.
		if whole := size(mainScreen); size(altScreen) != whole {
			s.Alt.Top, s.Alt.Bottom, s.Alt.Left, s.Alt.Right = 0, whole.Dy(), 0, whole.Dx()
		}
		s.Alt = handover.Screen{
			Top: s.Alt.Top, Bottom: s.Alt.Bottom, Left: s.Alt.Left, Right: s.Alt.Right,
			Saved: s.Alt.Saved, KittyFlags: s.Alt.KittyFlags,
		}
	}

	s.Unfinished = unfinished(e)

	for mode, setting := range get[ansi.Modes](e, "modes") {
		if setting == ansi.ModeSet || setting == ansi.ModeReset {
			_, private := mode.(ansi.DECMode)
			s.Modes = append(s.Modes, handover.Mode{Number: mode.Mode(), Private: private, Set: setting.IsSet()})
		}
	}
	slices.SortFunc(s.Modes, func(a, b handover.Mode) int {
		if a.Private != b.Private && a.Private {
			return 1
		} else if a.Private != b.Private {
			return -1
		}
		return a.Number - b.Number
	})
	s.OtherKeys = get[int](e, "modifyOtherKeys")
	s.RectangleExtent = get[bool](e, "rectExtent")
	s.SingleShift = get[int](e, "gsingle")
	s.LastChar = get[rune](e, "lastChar")
	stops := get[*uv.TabStops](e, "tabstops")
	for x := range stops.Width() {
		if stops.IsStop(x) {
			s.TabStops = append(s.TabStops, x)
		}
	}

	s.Icon, s.Title = get[string](e, "iconName"), get[string](e, "title")
	titles := field(e, "titleStack")
	for i := range titles.Len() {
		t := titles.Index(i)
		s.Titles = append(s.Titles, handover.Title{
			Icon: get[string](t, "iconName"), Title: get[string](t, "title"), Which: get[int](t, "which"),
		})
	}

	s.Palette = map[int]handover.Color{}
	palette := field(e, "oscColors")
	for i := range palette.Len() {
		if c := toColor(palette.Index(i)); c != 0 {
			s.Palette[i] = c
		}
	}
	s.Foreground = toColor(field(e, "fgColor"))
	s.Background = toColor(field(e, "bgColor"))
	s.Cursor = toColor(field(e, "curColor"))
	return s, nil
}

func captureScreen(scr reflect.Value) (s handover.Screen) {
	lines := get[*uv.RenderBuffer](scr, "buf").Lines
	for _, line := range lines {
		for _, c := range line {
			s.Cells = append(s.Cells, handover.Cell{
				Text: c.Content, Width: c.Width, Style: toStyle(c.Style), Link: handover.Link(c.Link),
			})
		}
	}
	wrapped := field(scr, "wrapped")
	for y := range wrapped.Len() {
		s.Lines = append(s.Lines, uint8(wrapped.Index(y).Uint()))
	}
	area := get[uv.Rectangle](scr, "scroll")
	s.Top, s.Bottom, s.Left, s.Right = area.Min.Y, area.Max.Y, area.Min.X, area.Max.X

	cur := get[cvt.Cursor](scr, "cur")
	s.Cursor = handover.Cursor{X: cur.X, Y: cur.Y, Style: toStyle(cur.Pen), Link: handover.Link(cur.Link)}
	s.Shape = 1 + 2*int(cur.Style)
	if cur.Steady {
		s.Shape++
	}
	s.Hidden = cur.Hidden

	saved := field(scr, "saved")
	pos := get[uv.Position](saved, "Position")
	s.Saved = handover.Cursor{
		X: pos.X, Y: pos.Y,
		Wrap:   get[bool](saved, "atPhantom"),
		Style:  toStyle(get[uv.Style](saved, "pen")),
		Link:   handover.Link(get[uv.Link](saved, "link")),
		Origin: get[bool](saved, "originMode"),
	}
	captureCharsets(saved, &s.Saved)

	s.KittyFlags = append(slices.Clone(get[[]int](scr, "kittyStack")), get[int](scr, "kittyFlags"))
	return s
}

// unfinished returns output that brings a parser into the state it is in now. This
// is not all it got: a line feed in the middle of a sequence has moved the cursor
// already.
func unfinished(e reflect.Value) (b []byte) {
	p := reflect.ValueOf(get[*ansi.Parser](e, "parser")).Elem()
	cmd, n := get[int](p, "cmd"), get[int](p, "paramsLen")
	data := get[[]byte](p, "data")[:get[int](p, "dataLen")]
	if sixel := get[[]byte](e, "sixelData"); sixel != nil {
		data = sixel
	}

	state := get[parser.State](p, "state")
	switch state {
	case parser.GroundState:
		return nil
	case parser.Utf8State:
		for i := range n {
			b = append(b, byte(cmd>>(8*i)))
		}
		return b
	case parser.EscapeState:
		return []byte("\x1b")
	case parser.EscapeIntermediateState:
		return []byte{'\x1b', byte(parser.Intermediate(cmd))}
	case parser.OscStringState:
		return append([]byte("\x1b]"), data...)
	case parser.SosStringState:
		return append([]byte("\x1bX"), data...)
	case parser.PmStringState:
		return append([]byte("\x1b^"), data...)
	case parser.ApcStringState:
		return append([]byte("\x1b_"), data...)
	case parser.CsiEntryState, parser.CsiParamState, parser.CsiIntermediateState:
		b = []byte("\x1b[")
	case parser.DcsEntryState, parser.DcsParamState, parser.DcsIntermediateState, parser.DcsStringState:
		b = []byte("\x1bP")
	default:
		panic("new parser state")
	}

	if c := parser.Prefix(cmd); c != 0 {
		b = append(b, byte(c))
	}
	params := get[[]int](p, "params")
	for i, param := range params[:min(n+1, len(params))] {
		separator := byte(';')
		if param < 0 { // the flag for more of the same parameter is the sign
			param &= parser.ParamMask
			separator = ':'
		}
		if param != parser.MissingParam {
			b = strconv.AppendInt(b, int64(param), 10)
		}
		if i < n {
			b = append(b, separator)
		}
	}
	if c := parser.Intermediate(cmd); c != 0 {
		b = append(b, byte(c))
	}
	if state == parser.DcsStringState {
		if c := parser.Command(cmd); c != 0 {
			b = append(b, byte(c))
		}
		b = append(b, data...)
	}
	return b
}

func captureCharsets(v reflect.Value, c *handover.Cursor) {
	for i, set := range get[[4]cvt.CharSet](v, "charsets") {
		switch {
		case len(set) == 0:
			c.Charsets[i] = 'B'
		case maps.Equal(set, cvt.UK):
			c.Charsets[i] = 'A'
		case maps.Equal(set, cvt.SpecialDrawing):
			c.Charsets[i] = '0'
		default:
			panic("new character set")
		}
	}
	c.GL, c.GR = get[int](v, "gl"), get[int](v, "gr")
}

func toColor(v reflect.Value) handover.Color {
	if v.IsNil() {
		return 0
	}
	c, ok := v.Interface().(ansi.Color)
	if !ok {
		panic(fmt.Sprintf("a color is a %v", v.Type()))
	}
	return handover.NewColor(c)
}

func toStyle(s uv.Style) handover.Style {
	return handover.Style{
		Fg: handover.NewColor(s.Fg), Bg: handover.NewColor(s.Bg), Line: handover.NewColor(s.UnderlineColor),
		Underline: uint8(s.Underline), Attrs: s.Attrs,
	}
}

func fromStyle(s handover.Style) uv.Style {
	return uv.Style{
		Fg: s.Fg.Color(), Bg: s.Bg.Color(), UnderlineColor: s.Line.Color(),
		Underline: uv.Underline(s.Underline), Attrs: s.Attrs,
	}
}

// initial is the cursor of a new emulator. Restoring a cursor that was never
// saved gives the same.
var initial = handover.Cursor{Charsets: [4]byte{'B', 'B', 'B', 'B'}, GR: 1}

// Restore gives a new emulator the state of another one of the same size. No
// other goroutine may use it meanwhile, not even to read its replies: Restore
// throws them away.
func Restore(emu *cvt.Emulator, s handover.Emulator) error {
	w, h := emu.Width(), emu.Height()
	for _, scr := range []*handover.Screen{&s.Main, &s.Alt} {
		if scr == &s.Alt && !s.OnAlt {
			break
		}
		if len(scr.Cells) != w*h || len(scr.Lines) != h {
			return errors.New("the saved screen has another size")
		}
	}

	drained := make(chan struct{})
	go func() {
		defer close(drained)
		buf := make([]byte, 256)
		for {
			if n, err := emu.Read(buf); n == 0 || err != nil {
				return
			}
		}
	}()
	defer func() {
		_, _ = emu.InputPipe().Write(nil)
		<-drained
	}()

	r := restorer{emu: emu, w: w, h: h}
	r.global(&s)
	const enterAlt, leaveAlt = "\x1b[?1047h", "\x1b[?1047l"
	switch {
	case s.OnAlt:
		r.screen(&s.Main)
		r.send(enterAlt)
		r.screen(&s.Alt)
	case s.Alt.Saved != initial || len(s.Alt.KittyFlags) > 1 || s.Alt.KittyFlags[0] != 0 || !r.wholeScreen(&s.Alt):
		r.send(enterAlt)
		r.screen(&s.Alt)
		r.send(leaveAlt)
		fallthrough
	default:
		r.screen(&s.Main)
	}
	r.modes(s.Modes)
	switch s.SingleShift {
	case 2:
		r.send("\x1bN")
	case 3:
		r.send("\x1bO")
	}
	_, _ = emu.Write(s.Unfinished)
	return nil
}

type restorer struct {
	emu  *cvt.Emulator
	w, h int
}

func (r *restorer) send(format string, args ...any) {
	_, _ = fmt.Fprintf(r.emu, format, args...)
}

func (r *restorer) moveTo(x, y int) { r.send("\x1b[%d;%dH", y+1, x+1) }

// global restores what the screens share, apart from the modes.
func (r *restorer) global(s *handover.Emulator) {
	if s.LastChar != 0 {
		r.send("%c", s.LastChar) // the cells cover it
	}
	r.send("\x1b[3g")
	for _, x := range s.TabStops {
		r.moveTo(x, 0)
		r.send("\x1bH")
	}
	for _, t := range s.Titles {
		r.send("\x1b]1;%s\x07\x1b]2;%s\x07\x1b[22;%dt", t.Icon, t.Title, t.Which%3)
	}
	if s.Icon != "" || s.Title != "" || len(s.Titles) > 0 {
		r.send("\x1b]1;%s\x07\x1b]2;%s\x07", s.Icon, s.Title)
	}
	for i, c := range s.Palette {
		r.send("\x1b]4;%d;%s\x07", i, ansi.XRGBColor{Color: c.Color()})
	}
	for i, c := range []handover.Color{s.Foreground, s.Background, s.Cursor} {
		if c != 0 {
			r.send("\x1b]%d;%s\x07", 10+i, ansi.XRGBColor{Color: c.Color()})
		}
	}
	if s.RectangleExtent {
		r.send("\x1b[2*x")
	}
	if s.OtherKeys != 0 {
		r.send("\x1b[>4;%dm", s.OtherKeys)
	}
	for _, m := range s.Modes {
		if m.Private && m.Number == ansi.ModeLeftRightMargin.Mode() && m.Set {
			r.send("\x1b[?69h") // the margins of both screens need it
		}
	}
}

// modes restores the modes that are not restored with a screen.
func (r *restorer) modes(modes []handover.Mode) {
	for _, set := range []bool{false, true} { // some switch another one off
		for _, m := range modes {
			var mode ansi.Mode = ansi.ANSIMode(m.Number)
			if m.Private {
				mode = ansi.DECMode(m.Number)
			}
			switch mode {
			case ansi.ModeOrigin, ansi.ModeTextCursorEnable, ansi.ModeLeftRightMargin, ansi.ModeSynchronizedOutput,
				ansi.ModeAltScreen, ansi.ModeSaveCursor, ansi.ModeAltScreenSaveCursor:
				continue
			}
			if m.Set != set {
				continue
			}
			if set {
				r.send("%s", ansi.SetMode(mode))
			} else {
				r.send("%s", ansi.ResetMode(mode))
			}
		}
	}
}

func (r *restorer) wholeScreen(s *handover.Screen) bool {
	return s.Top <= 0 && s.Left <= 0 && s.Bottom >= r.h && s.Right >= r.w
}

// Characters for the effect they have on the cursor. They have more than one
// byte, since the emulator remembers the last character of one byte for REP.
const narrow, wide = "─", "界"

// screen restores the screen that is on. The modes must be the initial ones.
func (r *restorer) screen(s *handover.Screen) {
	r.cursor(initial)

	// Writing past the end of a row is the only way to make it continue on the
	// next one. The cells cover the characters.
	for y, line := range s.Lines {
		last := y == r.h-1
		if last && line&3 != 0 {
			if r.h < 3 {
				continue
			}
			r.send("\x1b[1;%dr", r.h-1) // keep the screen from scrolling
		}
		r.moveTo(r.w-1, y)
		switch line & 3 {
		case 1:
			r.send(narrow + narrow)
		case 2: // a wide character did not fit
			r.send(wide)
		}
		if last {
			r.send("\x1b[r")
		}
		for i := range 4 {
			if line&(4<<i) != 0 {
				r.moveTo(0, y)
				r.send("\x1b]133;%c\x07", 'A'+i)
			}
		}
	}
	for i, c := range s.Cells {
		r.setCell(i%r.w, i/r.w, uv.Cell{Content: c.Text, Width: c.Width, Style: fromStyle(c.Style), Link: uv.Link(c.Link)})
	}

	if !r.wholeScreen(s) {
		r.send("\x1b[%d;%dr\x1b[%d;%ds", s.Top+1, s.Bottom, s.Left+1, s.Right)
	}
	if s.Saved != initial {
		r.cursor(s.Saved)
		r.send("\x1b7")
	}
	r.cursor(s.Cursor)
	r.send("\x1b[%d q", s.Shape)
	if s.Hidden {
		r.send("\x1b[?25l")
	} else {
		r.send("\x1b[?25h")
	}

	for i, flags := range s.KittyFlags {
		if i == 0 {
			r.send("\x1b[=%du", flags)
		} else {
			r.send("\x1b[>%du", flags)
		}
	}
}

func (r *restorer) setCell(x, y int, c uv.Cell) {
	if x > 0 && c == (uv.Cell{}) {
		return // the emulator puts it behind a wide character
	}
	if old := r.emu.CellAt(x, y); old == nil || *old != c {
		r.emu.SetCell(x, y, &c)
	}
}

// cursor sets the cursor, and how it writes. Where the emulator is about to wrap
// is the result of writing in the last column.
func (r *restorer) cursor(c handover.Cursor) {
	style := fromStyle(c.Style)
	r.send("\x1b[?6l\x1b[m%s\x1b]8;%s;%s\x07", style.String(), c.Link.Params, c.Link.URL)
	for i, set := range c.Charsets {
		r.send("\x1b%c%c", '('+i, set)
	}
	r.send("%s%s", [...]string{"\x0f", "\x0e", "\x1bn", "\x1bo"}[c.GL&3], [...]string{"", "\x1b~", "\x1b}", "\x1b|"}[c.GR&3])
	r.moveTo(c.X, c.Y)
	if c.Wrap {
		first := max(c.X-1, 0) // may be a wide character that reaches into the next cell
		var covered []uv.Cell
		for x := first; x < r.w; x++ {
			covered = append(covered, *r.emu.CellAt(x, c.Y))
		}
		if c.X < r.w-1 {
			r.send(wide)
		} else {
			r.send(narrow)
		}
		for i, cell := range covered {
			r.setCell(first+i, c.Y, cell)
		}
	}
	if c.Origin {
		r.send("\x1b[?6h") // does not move the cursor
	}
}
