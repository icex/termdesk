package vtstate

import (
	"bytes"
	"encoding/gob"
	"fmt"
	"image/color"
	"io"
	"maps"
	"math/rand"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unsafe"

	"charm.land/cvt"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/ansi/parser"
	"github.com/icex/termdesk/internal/handover"
)

// emulator returns an emulator whose replies are thrown away, and a function
// that ends it.
func emulator(w, h int) (*cvt.Emulator, func()) {
	emu := cvt.NewSafeEmulator(w, h)
	emu.SetScrollbackSink(func(uv.Line) {}) // like termdesk, which has its own
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 1024)
		for {
			if _, err := emu.Read(buf); err != nil {
				return
			}
		}
	}()
	return emu.Emulator, func() { emu.Close(); <-done }
}

// rebuild returns a copy of an emulator made from its state, which goes through
// a file in between.
func rebuild(t *testing.T, emu *cvt.Emulator) (*cvt.Emulator, func()) {
	t.Helper()
	state, err := Capture(emu)
	if err != nil {
		t.Fatal(err)
	}
	var file bytes.Buffer
	if err := gob.NewEncoder(&file).Encode(state); err != nil {
		t.Fatal(err)
	}
	var loaded handover.Emulator
	if err := gob.NewDecoder(&file).Decode(&loaded); err != nil {
		t.Fatal(err)
	}
	second := cvt.NewSafeEmulator(emu.Width(), emu.Height())
	second.SetScrollbackSink(func(uv.Line) {})
	if err := Restore(second.Emulator, loaded); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 1024)
		for {
			if n, err := second.Read(buf); err != nil {
				return
			} else if n == 0 {
				continue
			}
		}
	}()
	return second.Emulator, func() { second.Close(); <-done }
}

// Fields of the emulator that are not part of its state, or are not kept.
var (
	notState = map[string]string{
		"handlers":       "functions",
		"logger":         "for debugging",
		"cb":             "functions",
		"clusters":       "a cache",
		"pr":             "I/O",
		"pw":             "I/O",
		"closed":         "I/O",
		"reference":      "only for cvt's own tests",
		"scrs":           "compared on their own",
		"scr":            "compared on its own",
		"modes":          "compared on their own",
		"parser":         "compared on its own",
		"colors":         "set by the host, which termdesk does not do",
		"defaultFg":      "set by the host",
		"defaultBg":      "set by the host",
		"defaultCur":     "set by the host",
		"lightBg":        "follows from the background color",
		"cwd":            "termdesk asks the system",
		"cellWidth":      "set by the host",
		"cellHeight":     "set by the host",
		"syncScr":        "vtfix keeps the screen live",
		"syncStart":      "vtfix keeps the screen live",
		"upload":         "images are not kept",
		"sixelRegisters": "images are not kept",
	}
	notScreenState = map[string]string{
		"cb":         "functions",
		"buf":        "compared on its own",
		"scrollback": "termdesk has its own",
		"rotate":     "scratch space",
		"rotateUsed": "scratch space",
		"used":       "a bound, not a value",
		"gfx":        "images are not kept",
		"reference":  "only for cvt's own tests",
	}
	// The alternate screen loses these when a program switches to it.
	notHiddenState = map[string]string{
		"cur":     "a copy of the one of the main screen",
		"wrapped": "cleared",
	}
)

// fieldOf returns a field of a struct, also a private one.
func fieldOf(v reflect.Value, name string) any {
	f := v.FieldByName(name)
	return reflect.NewAt(f.Type(), unsafe.Pointer(f.UnsafeAddr())).Elem().Interface()
}

// differences lists the state in which two emulators differ. A field that a new
// version of the emulator adds shows up here until it is kept or listed above.
func differences(a, b *cvt.Emulator) (list []string) {
	differ := func(name string, a, b any) {
		if !sameState(reflect.ValueOf(a), reflect.ValueOf(b)) {
			list = append(list, fmt.Sprintf("%s: %.300v, want %.300v", name, fmt.Sprintf("%+v", b), fmt.Sprintf("%+v", a)))
		}
	}
	va, vb := reflect.ValueOf(a).Elem(), reflect.ValueOf(b).Elem()
	for f := range va.Type().Fields() {
		if notState[f.Name] == "" && (f.Name != "mainPhantom" || a.IsAltScreen()) {
			differ(f.Name, fieldOf(va, f.Name), fieldOf(vb, f.Name))
		}
	}
	differ("alternate screen", a.IsAltScreen(), b.IsAltScreen())
	differ("parser", parserState(va), parserState(vb))

	modes := func(e reflect.Value) ansi.Modes {
		m := maps.Clone(fieldOf(e, "modes").(ansi.Modes))
		// Each screen has its cursor. The mode only tells what was asked last,
		// and there are three ways to switch between the screens.
		for _, mode := range []ansi.Mode{
			ansi.ModeTextCursorEnable, ansi.ModeAltScreen, ansi.ModeSaveCursor, ansi.ModeAltScreenSaveCursor,
		} {
			delete(m, mode)
		}
		return m
	}
	differ("modes", modes(va), modes(vb))

	for i := range 2 {
		sa, sb := va.FieldByName("scrs").Index(i), vb.FieldByName("scrs").Index(i)
		la := fieldOf(sa, "buf").(*uv.RenderBuffer).Lines
		lb := fieldOf(sb, "buf").(*uv.RenderBuffer).Lines
		hidden := i == 1 && !a.IsAltScreen()
		if !hidden {
			for y := range la {
				for x := range la[y] {
					differ(fmt.Sprintf("screen %d, cell %d,%d", i, x, y), la[y][x], lb[y][x])
				}
			}
		}
		for f := range sa.Type().Fields() {
			if notScreenState[f.Name] != "" || hidden && notHiddenState[f.Name] != "" {
				continue
			}
			fa, fb := fieldOf(sa, f.Name), fieldOf(sb, f.Name)
			if f.Name == "scroll" {
				// The screen gets its size, and new margins, when it is shown.
				if len(la) != a.Height() || len(la[0]) != a.Width() {
					fa = uv.Rect(0, 0, a.Width(), a.Height())
				}
				if len(lb) != b.Height() || len(lb[0]) != b.Width() {
					fb = uv.Rect(0, 0, b.Width(), b.Height())
				}
			}
			if f.Name == "wrapped" && a.Height() < 3 {
				continue // the last row can only continue below a scroll region
			}
			differ(fmt.Sprintf("screen %d, %s", i, f.Name), fa, fb)
		}
	}
	return list
}

func parserState(e reflect.Value) string {
	p := reflect.ValueOf(fieldOf(e, "parser")).Elem()
	switch state := fieldOf(p, "state").(byte); state {
	case parser.GroundState, parser.EscapeState:
		return parser.StateNames[state] // clears the rest before it goes on
	case parser.Utf8State:
		n := fieldOf(p, "paramsLen").(int)
		return fmt.Sprintf("%s %x", parser.StateNames[state], fieldOf(p, "cmd").(int)&(1<<(8*n)-1))
	default:
		n := fieldOf(p, "paramsLen").(int)
		params := fieldOf(p, "params").([]int)
		params = params[:min(n+1, len(params))]
		data := fieldOf(p, "data").([]byte)[:fieldOf(p, "dataLen").(int)]
		if state >= parser.EscapeIntermediateState {
			params = nil // of the last sequence
		}
		if state < parser.DcsStringState || state == parser.EscapeIntermediateState {
			data = nil
		}
		return fmt.Sprintf("%s %x %x %q %d", parser.StateNames[state], fieldOf(p, "cmd"), params, data, fieldOf(p, "runeLeft"))
	}
}

// sameState compares values. Colors are equal if they look the same, and an
// empty slice equals none.
func sameState(a, b reflect.Value) bool {
	if a.IsValid() != b.IsValid() {
		return false
	}
	if !a.IsValid() {
		return true
	}
	if a.Type().Implements(reflect.TypeFor[color.Color]()) && b.Type().Implements(reflect.TypeFor[color.Color]()) {
		return handover.NewColor(a.Interface().(color.Color)) == handover.NewColor(b.Interface().(color.Color))
	}
	if a.Type() != b.Type() {
		return false
	}
	switch a.Kind() {
	case reflect.Struct:
		ca, cb := reflect.New(a.Type()).Elem(), reflect.New(b.Type()).Elem()
		ca.Set(a)
		cb.Set(b)
		for f := range a.Type().Fields() {
			if !sameState(reflect.ValueOf(fieldOf(ca, f.Name)), reflect.ValueOf(fieldOf(cb, f.Name))) {
				return false
			}
		}
		return true
	case reflect.Slice, reflect.Array:
		if a.Len() != b.Len() {
			return false
		}
		for i := range a.Len() {
			ea, eb := a.Index(i), b.Index(i)
			if ea.Kind() == reflect.Interface {
				ea, eb = ea.Elem(), eb.Elem()
			}
			if !sameState(ea, eb) {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(a.Interface(), b.Interface())
}

// movedWhileWrapping reports a state that the emulator should not be in: it is
// about to wrap, and the cursor is not at the end of the row any more. CSI L, CSI M
// and tabs do that. Restore lets the program go on where the cursor is.
func movedWhileWrapping(emu *cvt.Emulator) bool {
	state, err := Capture(emu)
	if err != nil {
		panic(err)
	}
	moved := false
	e := reflect.ValueOf(emu).Elem()
	for i, scr := range []handover.Screen{state.Main, state.Alt} {
		cur, saved := e.FieldByName("atPhantom").Bool(), e.FieldByName("scrs").Index(i).FieldByName("saved").FieldByName("atPhantom").Bool()
		if i == 0 && state.OnAlt {
			cur = e.FieldByName("mainPhantom").Bool()
		}
		hidden := i == 1 && !state.OnAlt
		moved = moved || cur && !hidden && !scr.Cursor.Wrap || saved && !scr.Saved.Wrap
	}
	return moved
}

// check rebuilds an emulator and compares it with the original, also after both
// got the same further output.
func check(t *testing.T, w, h int, before string, after ...string) {
	t.Helper()
	first, end := emulator(w, h)
	defer end()
	_, _ = first.Write([]byte(before))
	if movedWhileWrapping(first) {
		return
	}
	untouched, end := emulator(w, h)
	defer end()
	_, _ = untouched.Write([]byte(before))

	second, end := rebuild(t, first)
	defer end()
	for _, d := range differences(untouched, first) {
		t.Errorf("after %.200q, reading the state changed %s", before, d)
	}
	for _, d := range differences(first, second) {
		t.Errorf("after %.200q, %s", before, d)
	}
	for _, s := range after {
		_, _ = first.Write([]byte(s))
		_, _ = second.Write([]byte(s))
		for _, d := range differences(first, second) {
			t.Errorf("after %.200q and %.200q, %s", before, s, d)
		}
	}
}

func TestRebuild(t *testing.T) {
	const restoreCursor = "\x1b8restored"
	for name, c := range map[string]struct {
		before string
		after  []string
	}{
		"nothing":          {"", []string{"text\r\n"}},
		"text":             {"one\r\ntwo\r\n  three", []string{" four", "\x1b[2J"}},
		"attributes":       {"\x1b[1mA\x1b[2mB\x1b[3mC\x1b[4mD\x1b[5mE\x1b[6mF\x1b[7mG\x1b[8mH\x1b[9mI", []string{"J\x1b[22mK"}},
		"underlines":       {"\x1b[4:2ma\x1b[4:3mb\x1b[4:4mc\x1b[4:5md\x1b[58:5:9me\x1b[58:2::1:2:3mf", []string{"g"}},
		"colors":           {"\x1b[31;42ma\x1b[91;102mb\x1b[38;5;200;48;5;3mc\x1b[38;2;1;2;3;48;2;4;5;6md", []string{"e\x1b[K"}},
		"other colors":     {"\x1b[38:3::10:20:30ma\x1b[48:4::10:20:30:40mb\x1b[38:1mc", []string{"d"}},
		"colored blanks":   {"\x1b[41m\x1b[2J\x1b[Hx\x1b[44m\x1b[K", []string{"y"}},
		"links":            {"\x1b]8;id=1;https://example.com/a;b\x1b\\link", []string{"more\x1b]8;;\x1b\\none"}},
		"wide":             {"日本語 👨‍👩‍👧 e\u0301 🇷🇴 ☺️", []string{"語", "\b\bx"}},
		"mark on its own":  {"\u0301a\u0301", []string{"b"}},
		"half covered":     {"日本\x1b[2Gx", []string{"y"}},
		"wrapped":          {strings.Repeat("wrapped ", 30), []string{"end"}},
		"wrapped wide":     {strings.Repeat("a日", 40), []string{"end"}},
		"wraps next":       {strings.Repeat("x", 40), []string{"y"}},
		"wraps next, wide": {strings.Repeat("日", 20), []string{"y"}},
		"wraps next, then erased": {
			strings.Repeat("x", 40) + "\x1b[K", []string{"y"},
		},
		"wraps next, wrap off":    {strings.Repeat("x", 40) + "\x1b[?7l", []string{"y", "\x1b[?7hz"}},
		"no wrap":                 {"\x1b[?7l" + strings.Repeat("x", 50), []string{"y"}},
		"wrapped below margins":   {"\x1b[1;5r\x1b[10;35Habcdefghijk", []string{"l"}},
		"prompt marks":            {"\x1b]133;A\x07$ \x1b]133;B\x07ls\r\n\x1b]133;C\x07file\r\n\x1b]133;D;0\x07", []string{"$ "}},
		"margins":                 {"\x1b[3;7r\x1b[5;5Hx", []string{strings.Repeat("\n", 9) + "y", "\x1b[H\x1bMz"}},
		"origin":                  {"\x1b[3;7r\x1b[?6h\x1b[2;2Hx", []string{"\x1b[4;4Hy", "\x1b[?6l\x1b[4;4Hz"}},
		"origin, outside":         {"\x1b[3;7r\x1b[9;3H\x1b[?6h", []string{"x", "\r\nz"}},
		"side margins":            {"\x1b[?69h\x1b[5;20s\x1b[2;6r\x1b[3;6Habc", []string{"\x1b[4@", "\x1b[?69l\x1b[4P"}},
		"side margins off":        {"\x1b[?69h\x1b[5;20s\x1b[?69l", []string{"\x1b[?69habc"}},
		"insert":                  {"abc\r\x1b[4h", []string{"x"}},
		"line feed moves to left": {"\x1b[20habc", []string{"\nd"}},
		"saved cursor":            {"\x1b[3;4H\x1b[1;31m\x1b(0\x1b7\x1b[H\x1b[m\x1b(Bx", []string{restoreCursor}},
		"saved before margins":    {"\x1b[2;2H\x1b7\x1b[3;7r\x1b[?6h", []string{restoreCursor}},
		"saved with origin":       {"\x1b[3;7r\x1b[?6h\x1b[2;2H\x1b7\x1b[?6l\x1b[H", []string{restoreCursor, "\x1b[1;1Hx"}},
		"saved before wrapping":   {strings.Repeat("x", 40) + "\x1b7\x1b[5;5H", []string{restoreCursor}},
		"saved with link":         {"\x1b]8;;http://a\x07\x1b7\x1b]8;;\x07", []string{restoreCursor}},
		"line drawing":            {"\x1b(0lqk\x1b)A", []string{"x\x0e$\x0f"}},
		"character sets":          {"\x1b*0\x1b+A\x1bn\x1b}", []string{"q", "\x1bo$", "\x0fq"}},
		"single shift":            {"\x1b*0a\x1bN", []string{"qq"}},
		"tab stops":               {"\x1b[3g\x1b[4G\x1bH\x1b[30G\x1bH\r", []string{"\ta\tb\tc"}},
		"no tab stops":            {"\x1b[3g", []string{"\ta"}},
		"cursor shape":            {"\x1b[4 q", []string{"\x1b[0 q"}},
		"cursor bar":              {"\x1b[5 q\x1b[?25l", []string{"\x1b[?25h"}},
		"repeat":                  {"ab", []string{"\x1b[3b"}},
		"repeat after moving":     {"ab\x1b[5;5H", []string{"\x1b[3b"}},
		"titles": {
			"\x1b]1;icon\x07\x1b]2;title ─ 日本\x07\x1b[22;0t\x1b]0;second\x07\x1b[22;1t\x1b]2;third\x07\x1b[22;2t\x1b]2;\x07",
			[]string{"\x1b[23;0t", "\x1b[23;0t", "\x1b[23;0t"},
		},
		"palette": {"\x1b]4;1;rgb:12/34/56;200;#abcdef\x07\x1b]10;rgb:1/2/3\x07\x1b]11;#fff\x07\x1b]12;#123456\x07", []string{"\x1b]104\x07\x1b]110\x07"}},
		"modes": {
			"\x1b[?1h\x1b=\x1b[?1002h\x1b[?1006h\x1b[?2004h\x1b[?1004h\x1b[?1007h\x1b[?2031h\x1b[?2048h\x1b[?4242h",
			[]string{"\x1b[?1002l\x1b[?2004l"},
		},
		"pixel mouse":         {"\x1b[?1006h\x1b[?1016h", []string{"\x1b[?1016l"}},
		"modifyOtherKeys":     {"\x1b[>4;2m", []string{"\x1b[>4m"}},
		"rectangles of cells": {"\x1b[2*xabc\r\ndef", []string{"\x1b[1;1;2;2;1$r"}},
		"kitty keys":          {"\x1b[=1u\x1b[>5u\x1b[>7u", []string{"\x1b[<u", "\x1b[<u", "\x1b[<u"}},
		"full kitty stack":    {strings.Repeat("\x1b[>1u\x1b[>3u", 6), []string{"\x1b[<4u"}},
		"alternate screen": {
			"main\x1b[31m\x1b[5;5H\x1b[?1049h\x1b[2;8r\x1b[Halt\x1b[1;32m",
			[]string{"\x1b[7;7Hmore", "\x1b[?1049lback", "\x1b[?1049hagain"},
		},
		"alternate screen, plain": {
			"main\x1b7\x1b[3;3H\x1b[33m\x1b[?1047halt\x1b[4;4H\x1b7\x1b[H",
			[]string{restoreCursor, "\x1b[?1047lback", restoreCursor},
		},
		"alternate screen, wrapping": {
			strings.Repeat("x", 40) + "\x1b[?1049h" + strings.Repeat("y", 40),
			[]string{"z", "\x1b[?1049lz"},
		},
		"alternate screen, shifted": {
			"\x1b(0\x1b[?1049h\x1b(Bq",
			[]string{"q", "\x1b[?1049lq"},
		},
		"alternate screen, cursor": {
			"\x1b[?25l\x1b[6 q\x1b[?1049h\x1b[?25h\x1b[2 q",
			[]string{"\x1b[?1049l"},
		},
		"alternate screen, keys": {
			"\x1b[>1u\x1b[?1049h\x1b[>7u\x1b[>5u",
			[]string{"\x1b[<u", "\x1b[?1049l", "\x1b[<u"},
		},
		"alternate screen, left": {
			"main\x1b[?1049h\x1b[>1u\x1b[4;5H\x1b[31m\x1b7\x1b[3;6r\x1b[?1049l\x1b[2 q",
			[]string{"x", "\x1b[?1047h", restoreCursor, strings.Repeat("\n", 30) + "y"},
		},
	} {
		t.Run(name, func(t *testing.T) { check(t, 40, 12, c.before, c.after...) })
	}
}

// Output can end anywhere, also in a sequence.
func TestRebuildInSequence(t *testing.T) {
	for _, output := range []string{
		"\x1b[31mred\x1b[38;2;10;20;30;1mcolor\x1b[4:3;58:2::1:2:3mline",
		"\x1b[?1049;25h\x1b[>4;2m\x1b[=3;1u\x1b[!p\x1b[3 qx\x1b[ q\x1b[1;2;3;4$zy",
		"\x1b[;;5Hx\x1b[0;0H\x1b[;Hy\x1b[5:Hz",
		"\x1b[" + strings.Repeat("1;", 40) + "4mx",
		"\x1b[99999999999;7Hx\x1b[99999999999:7Hy",
		"\x1b(0q\x1b#8\x1b%Gx\x1b7\x1b\x1b[31my",
		"\x1b]2;title\x07x\x1b]0;other\x1b\\y\x1b]no number\x07z",
		"\x1b]2;latin\xe9 1, C1 \x90a\x9bb\x9dc\x07x",
		"\x1b]8;id=3;http://example.com/─❝\x1b\\link\x1b]8;;\x07",
		"\x1bP+q544e\x1b\\x\x1bP$qm\x1b\\y\x1bP1;2|17/ab\x1b\\z\x1bP=1s\x1b\\",
		"\x1bP0;1;0q\"1;1;4;6#0~~~~$-~~\x1b\\x",
		"\x1bP\x1b[31m\x1b\\x\x1bP\nq\x1b\\y\x1bP 0a日b\x1b\\z",
		"\x1b^private\x1b\\x\x1bXstring\x9cy\x1b_app\x1b\\z",
		"x\x9b31my\x9d2;title\x9cz\x90+q\x9cw❝\x9d2;a❝b\x9cv",
		"\x1b[3\x18mx\x1b]2;gone\x1ay",
		"a日e\u0301👨‍👩‍👧z",
	} {
		for cut := range len(output) {
			check(t, 20, 6, output[:cut], output[cut:cut+1], output[cut+1:])
			if t.Failed() {
				break
			}
		}
	}
}

// A control character in a sequence takes effect at once, and not again.
func TestRebuildAfterControlInSequence(t *testing.T) {
	first, end := emulator(20, 6)
	defer end()
	_, _ = first.Write([]byte("a\x1b[3\n"))
	second, end := rebuild(t, first)
	defer end()
	_, _ = second.Write([]byte("1mred"))
	if c := second.CellAt(1, 1); c.Content != "r" || c.Style.Fg != ansi.Red {
		t.Errorf("cell 1,1 is %+v, want a red r", c)
	}
}

// pieces are parts of output that stress what the state consists of.
var pieces = []string{
	"a", "bc ", "word word ", "日", "日本語", "e\u0301", "👨‍👩‍👧", "─", "\r\n", "\n", "\r", "\b",
	"\x1b[m", "\x1b[1;4;31m", "\x1b[7;48;5;22m", "\x1b[4:3;58;2;9;8;7m", "\x1b[38;2;1;2;3m", "\x1b[44m",
	"\x1b[K", "\x1b[1K", "\x1b[J", "\x1b[2J", "\x1b[X", "\x1b[3@", "\x1b[2P", "\x1b[L", "\x1b[M", "\x1b[S", "\x1b[T", "\x1b#8",
	"\x1b[A", "\x1b[3B", "\x1b[4C", "\x1b[2D", "\x1b[H", "\x1b[3;3H", "\x1b[99;99H", "\x1b[5G",
	"\x1b[r", "\x1b[2;5r", "\x1b[3;4r", "\x1b[?69h", "\x1b[?69l", "\x1b[2;9s", "\x1b[s", "\x1b[u",
	"\x1b[?6h", "\x1b[?6l", "\x1b[?7h", "\x1b[?7l", "\x1b[4h", "\x1b[4l", "\x1b[20h", "\x1b[20l",
	"\x1b7", "\x1b8", "\x1b[?1048h", "\x1b[?1048l", "\x1b[?1047h", "\x1b[?1047l", "\x1b[?1049h", "\x1b[?1049l",
	"\x1b(0", "\x1b(B", "\x1b)0", "\x1b*A", "\x0e", "\x0f", "\x1bn", "\x1bN", "\x1bO", "\x1b|",
	"\x1b[?25l", "\x1b[?25h", "\x1b[3 q", "\x1b[6 q", "\x1b[>1u", "\x1b[=3u", "\x1b[<u", "\x1b[>4;1m",
	"\x1b[3b", "\x1bD", "\x1bM", "\x1bE", "\x1bH", "\x1b[g", "\x1b[!p", "\x1bc",
	"\x1b]2;t\x07", "\x1b[22t", "\x1b[23t", "\x1b]133;A\x07", "\x1b]8;;http://a\x07", "\x1b]8;;\x07",
}

func TestRebuildRandomOutput(t *testing.T) {
	rounds := 1000
	if testing.Short() {
		rounds = 40
	}
	sizes := [][2]int{{1, 1}, {2, 2}, {3, 1}, {1, 4}, {5, 3}, {10, 6}, {23, 7}}
	for seed := range rounds {
		r := rand.New(rand.NewSource(int64(seed)))
		output := func() string {
			var sb strings.Builder
			for range r.Intn(60) {
				sb.WriteString(pieces[r.Intn(len(pieces))])
			}
			return sb.String()
		}
		size := sizes[r.Intn(len(sizes))]
		first := output()
		cut := r.Intn(len(first) + 1)
		check(t, size[0], size[1], first[:cut], first[cut:]+output(), output())
		if t.Failed() {
			t.Fatalf("seed %d, %v", seed, size)
		}
	}
}

func TestCaptureOfAnotherVersion(t *testing.T) {
	for _, emu := range []any{
		&struct{ scrs [2]cvt.Screen }{},
		&struct{ scrs int }{},
	} {
		_, err := capture(reflect.ValueOf(emu).Elem())
		if err == nil || !strings.Contains(err.Error(), "emulator") {
			t.Errorf("%T: error %v", emu, err)
		}
	}
}

func TestRestoreRejectsOtherSize(t *testing.T) {
	first, end := emulator(20, 5)
	defer end()
	state, err := Capture(first)
	if err != nil {
		t.Fatal(err)
	}
	for _, size := range [][2]int{{10, 5}, {20, 6}, {10, 10}} {
		second := cvt.NewEmulator(size[0], size[1])
		if err := Restore(second, state); err == nil {
			t.Errorf("a screen of 20x5 fits into %v", size)
		}
		second.Close()
	}
}

// The replies that rebuilding causes are not for the program.
func TestRestoreSendsNothing(t *testing.T) {
	first, end := emulator(20, 5)
	defer end()
	_, _ = first.Write([]byte("\x1b[?2048h\x1b[?2031h\x1b]11;#fff\x07"))
	state, err := Capture(first)
	if err != nil {
		t.Fatal(err)
	}
	second := cvt.NewEmulator(20, 5)
	if err := Restore(second, state); err != nil {
		t.Fatal(err)
	}
	go func() {
		_, _ = second.Write([]byte("\x1b[5n"))
		second.Close()
	}()
	got, _ := io.ReadAll(second)
	if want := "\x1b[?0n"; string(got) != want {
		t.Errorf("the program gets %q, want %q", got, want)
	}
}

func TestColorsKeepTheirKind(t *testing.T) {
	colors := []color.Color{
		nil, ansi.Black, ansi.BrightWhite, ansi.IndexedColor(0), ansi.IndexedColor(255),
		color.RGBA{A: 255}, color.RGBA{R: 1, G: 2, B: 3, A: 255},
	}
	for _, c := range colors {
		if got := handover.NewColor(c).Color(); got != c {
			t.Errorf("%T%v comes back as %T%v", c, c, got, got)
		}
	}
	if got := handover.NewColor(color.CMYK{C: 255}).Color(); got != (color.RGBA{G: 255, B: 255, A: 255}) {
		t.Errorf("cyan comes back as %v", got)
	}
	if n := len(slices.Compact(slices.Sorted(maps.Keys(map[handover.Color]bool{
		handover.NewColor(ansi.Black): true, handover.NewColor(ansi.IndexedColor(0)): true,
		handover.NewColor(color.Black): true, handover.NewColor(nil): true,
	})))); n != 4 {
		t.Errorf("four kinds of black give %d colors", n)
	}
}
