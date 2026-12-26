package terminal

import (
	"bytes"
	"encoding/gob"
	"fmt"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"charm.land/cvt"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/icex/termdesk/internal/handover"
)

// quietTerminal returns a terminal whose program prints nothing by itself.
func quietTerminal(cols, rows int) (*Terminal, *scriptedPty) {
	p := &scriptedPty{open: true, stop: make(chan struct{})}
	return NewWithDeps(p, cvt.NewSafeEmulator(cols, rows), cols, rows), p
}

func (t *Terminal) print(output string) { t.safeEmuWrite([]byte(output)) }

func captured(t *testing.T, tr *Terminal) handover.Terminal {
	t.Helper()
	s, err := tr.CaptureState()
	if err != nil {
		t.Fatal(err)
	}
	// Gob does not tell empty from missing, and the modes have no order.
	var file bytes.Buffer
	if err := gob.NewEncoder(&file).Encode(s); err != nil {
		t.Fatal(err)
	}
	s = handover.Terminal{}
	if err := gob.NewDecoder(&file).Decode(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// moved returns a copy of a terminal made from its state.
func moved(t *testing.T, tr *Terminal) (*Terminal, *scriptedPty) {
	t.Helper()
	p := &scriptedPty{open: true, stop: make(chan struct{})}
	second, err := newFromState(p, captured(t, tr))
	if err != nil {
		t.Fatal(err)
	}
	return second, p
}

func sameTerminal(t *testing.T, what string, want, got *Terminal) {
	t.Helper()
	w, g := captured(t, want), captured(t, got)
	for _, s := range []*handover.Terminal{&w, &g} {
		// The package vtstate explains why these are not kept.
		s.Emulator.Modes = slices.DeleteFunc(s.Emulator.Modes, func(m handover.Mode) bool {
			return m.Private && (m.Number == 25 || m.Number >= 1047 && m.Number <= 1049)
		})
	}
	compare := func(want, got any) {
		vw, vg := reflect.ValueOf(want), reflect.ValueOf(got)
		for i := range vw.NumField() {
			name, w, g := vw.Type().Field(i).Name, vw.Field(i).Interface(), vg.Field(i).Interface()
			if name != "History" && name != "Emulator" && !reflect.DeepEqual(w, g) {
				t.Errorf("%s: %s is %.500s, want %.500s", what, name, fmt.Sprintf("%+v", g), fmt.Sprintf("%+v", w))
			}
		}
	}
	compare(w, g)
	compare(w.Emulator, g.Emulator)
	if want.ScrollbackLen() != got.ScrollbackLen() || want.LinesScrolled() != got.LinesScrolled() {
		t.Errorf("%s: %d lines of %d saved, want %d of %d", what,
			got.ScrollbackLen(), got.LinesScrolled(), want.ScrollbackLen(), want.LinesScrolled())
	}
	for i := range want.ScrollbackLen() {
		if w, g := want.ScrollbackLine(i), got.ScrollbackLine(i); !reflect.DeepEqual(w, g) {
			t.Fatalf("%s: saved line %d is %.300v, want %.300v", what, i, g, w)
		}
	}
}

func TestStateRoundTrip(t *testing.T) {
	lines := func(n int, format string) string {
		var sb strings.Builder
		for i := range n {
			fmt.Fprintf(&sb, format+"\r\n", i)
		}
		return sb.String()
	}
	for name, c := range map[string]struct{ before, after string }{
		"history":          {lines(5000, "line %d"), lines(20, "more %d")},
		"full history":     {lines(12000, "line %d"), lines(20, "more %d")},
		"colored history":  {lines(300, "\x1b[1;4;3%[1]dm%[1]d\x1b[48;5;%[1]dm日本 e\u0301\x1b[38;2;1;2;%[1]dm x\x1b[m  "), lines(20, "%d")},
		"erased history":   {lines(100, "line %d") + "\x1b[3J" + lines(30, "%d"), lines(20, "%d")},
		"alternate screen": {lines(50, "%d") + "\x1b]2;editor\x07\x1b[?1049h\x1b[?1002h\x1b[?1006h\x1b[?2004h\x1b[?25l~", "\x1b[?1049l\x1b[?1002l\x1b[?2004l\x1b[?25h$ "},
		"mouse, two modes": {"\x1b[?1000h\x1b[?1003h\x1b[?1000h", "\x1b[?1000l"},
	} {
		t.Run(name, func(t *testing.T) {
			first, _ := quietTerminal(60, 10)
			defer first.Close()
			first.print(c.before)
			second, _ := moved(t, first)
			defer second.Close()
			sameTerminal(t, "moved", first, second)
			if first.Title() != second.Title() || first.IsCursorHidden() != second.IsCursorHidden() ||
				first.IsAltScreen() != second.IsAltScreen() || first.HasMouseMotionMode() != second.HasMouseMotionMode() {
				t.Error("title, cursor, screen or mouse mode got lost")
			}
			for _, tr := range []*Terminal{first, second} {
				tr.print(c.after)
			}
			sameTerminal(t, "after more output", first, second)
			for _, tr := range []*Terminal{first, second} {
				tr.Resize(45, 14)
				tr.print("resized\r\n")
			}
			sameTerminal(t, "after a resize", first, second)
		})
	}
}

// The output can be cut anywhere, also in the middle of a sequence.
func TestStateOfUnfinishedOutput(t *testing.T) {
	type events struct{ list []string }
	watch := func(tr *Terminal, e *events) {
		tr.SetOnClipboard(func(text string) { e.list = append(e.list, "copy "+text) })
		tr.SetOnImageGraphics(func(raw []byte, format ImageFormat, rows int) int {
			e.list = append(e.list, fmt.Sprintf("image %q", raw))
			return 0
		})
		tr.SetOnKittyGraphics(func(cmd *KittyCommand, raw []byte) *PlacementResult {
			e.list = append(e.list, fmt.Sprintf("kitty %q", raw))
			return nil
		})
	}
	for name, output := range map[string]string{
		"character":        "a日👨‍👩‍👧e\u0301z",
		"colors":           "\x1b[38;2;10;20;30;1mred\x1b[0m",
		"cursor":           "one\x1b[5;7Htwo\x1b[?1049hthree",
		"title":            "\x1b]2;a title 日本\x1b\\x\x1b]0;other\x07y",
		"link":             "\x1b]8;id=3;https://example.com/─\x07text\x1b]8;;\x1b\\",
		"copy":             "x\x1b]52;c;aGVsbG8=\x07y\x1b]52;c;d29ybGQ=\x1b\\z",
		"sixel":            "x\x1bP0;1;0q\"1;1;4;6#0~~~~\x1b\\y",
		"eight bit":        "x\x9b31my\x9d2;title\x9cz\x90q#0~\x9cw",
		"iterm":            "x\x1b]1337;File=inline=1;size=3:QUJD\x07y",
		"iterm, parts":     "x\x1b]1337;MultipartFile=inline=1\x07y\x1b]1337;FilePart=QUJD\x07\x1b]1337;FilePart=QUI=\x1b\\\x1b]1337;FileEnd\x07z",
		"kitty":            "x\x1b_Ga=q,i=1;QUJD\x1b\\y",
		"app state":        "x\x1b]667;state-response;e30=\x07y",
		"unknown":          "x\x1bP+q544e\x1b\\y\x1b^private\x1b\\z\x1bXstring\x1b\\",
		"sequence in one":  "\x1b[3\x1b[1mbold\x1b]2;cut\x1b[4mline",
		"aborted":          "\x1b[3\x18mx\x1b]2;gone\x1ay",
		"latin 1":          "x\x1b]2;caf\xe9 au lait\x07y",
		"C1 in a string":   "x\x1b]2;a\x90b\x9bc\x9dd\x07y\x1bP+q\x9b1m\x98z\x1b\\w",
		"mode, then print": "\x1b[?7l\x1b[1;999Habcdef\x1b[?7h",
		"control inside":   "abc\x1b[2\bDx\x1b[?\r7lyz\x1b(\b0q\x1b[1\t;3\rm\x1b\n7",
	} {
		t.Run(name, func(t *testing.T) {
			// The start arrives in pieces of this size, the rest in one.
			for _, size := range []int{1, len(output)} {
				for cut := range len(output) + 1 {
					func() {
						what := fmt.Sprintf("cut after %q", output[:cut])
						first, _ := quietTerminal(30, 6)
						defer first.Close()
						var want, got events
						watch(first, &want)
						for piece := range slices.Chunk([]byte(output[:cut]), size) {
							first.print(string(piece))
						}
						got.list = slices.Clone(want.list)
						second, _ := moved(t, first)
						defer second.Close()
						watch(second, &got)
						sameTerminal(t, what, first, second)
						for _, tr := range []*Terminal{first, second} {
							tr.print(output[cut:])
						}
						sameTerminal(t, what+", then finished", first, second)
						if !slices.Equal(got.list, want.list) {
							t.Errorf("%s: %q, want %q", what, got.list, want.list)
						}
					}()
					if t.Failed() {
						return
					}
				}
			}
		})
	}
}

// Images and other strings have a maximum size. The rest of a larger one is not text.
func TestOversizedStrings(t *testing.T) {
	large := strings.Repeat("QUJD", maxImageSize/4)
	parts := strings.Repeat("\x1b]1337;FilePart="+large[:1<<20]+"\x07", 5)
	for name, image := range map[string][2]string{
		"kitty":        {"\x1b_Gf=24;" + large, large + "\x1b\\"},
		"sixel":        {"\x1bPq" + large, large + "\x1b\\"},
		"sixel, 8 bit": {"\x90q" + large, large + "\x9c"},
		"iterm":        {"\x1b]1337;File=inline=1:" + large, large + "\x07"},
		"iterm, parts": {"\x1b]1337;MultipartFile=inline=1\x07" + parts, parts + "\x1b]1337;FileEnd\x07"},
		"copied text":  {"\x1b]52;c;" + large, large + "\x07"},
		"app state":    {"\x1b]667;state-response;" + large, large + "\x07"},
	} {
		t.Run(name, func(t *testing.T) {
			images := 0
			watch := func(tr *Terminal) {
				tr.SetOnKittyGraphics(func(*KittyCommand, []byte) *PlacementResult { images++; return nil })
				tr.SetOnImageGraphics(func([]byte, ImageFormat, int) int { images++; return 0 })
				tr.SetOnClipboard(func(string) { images++ })
			}
			first, _ := quietTerminal(20, 5)
			defer first.Close()
			watch(first)
			for piece := range slices.Chunk([]byte("a"+image[0]), 100_000) {
				first.print(string(piece))
			}
			second, _ := moved(t, first)
			defer second.Close()
			watch(second)
			for _, tr := range []*Terminal{first, second} {
				images = 0
				for piece := range slices.Chunk([]byte(image[1]+"b"), 100_000) {
					tr.print(string(piece))
				}
				tr.print("c")
				if got := shown(tr); got != "abc" || images != 0 {
					t.Errorf("the screen shows %.40q and %d images, want abc", got, images)
				}
				tr.print("\x1b_Gf=24;QUJD\x1b\\\x1b]1337;File=:QUJD\x07")
				if images != 2 {
					t.Errorf("%d of 2 smaller images arrive after it", images)
				}
			}
		})
	}
}

// Ctrl+C can end a program in the middle of an image. The next sequence ends it, as in
// other terminals, or the window would show nothing from then on.
func TestInterruptedStrings(t *testing.T) {
	for _, image := range []string{
		"\x1b_Ga=T,f=24;QUJD", "\x1bPq#0~~", "\x90q#0~~", "\x1b]1337;File=inline=1:QUJD",
		"\x1b]1337;MultipartFile=inline=1\x07\x1b]1337;FilePart=QUJD", "\x1b]52;c;QUJD", "\x1b]667;state-response;QUJD",
	} {
		for _, end := range []string{"^C\r\n\x1b[32m", "\x18", "\x1a"} {
			if got := scanOutput(t, "one ", image, end+"$ ls"); got != "one $ ls" {
				t.Errorf("after %q and %q: %q", image, end, got)
			}
		}
	}
}

func TestStateKeepsInputEncoding(t *testing.T) {
	for name, c := range map[string]struct {
		output string
		input  func(*Terminal)
		want   string
	}{
		"cursor keys":     {"\x1b[?1h", func(tr *Terminal) { tr.SendKey(uv.KeyUp, 0, "") }, "\x1bOA"},
		"kitty":           {"\x1b[>1u", func(tr *Terminal) { tr.SendKey(uv.KeyEnter, uv.ModShift, "") }, "\x1b[13;2u"},
		"modifyOtherKeys": {"\x1b[>4;2m", func(tr *Terminal) { tr.SendKey(uv.KeyEnter, uv.ModShift, "") }, "\x1b[27;2;13~"},
		"paste":           {"\x1b[?2004h", func(tr *Terminal) { tr.Paste("x") }, "\x1b[200~x\x1b[201~"},
		"wheel": {"\x1b[?1000h\x1b[?1006h", func(tr *Terminal) {
			tr.SendMouse(uv.MouseWheelEvent{X: 2, Y: 3, Button: uv.MouseWheelUp})
		}, "\x1b[<64;3;4M"},
	} {
		t.Run(name, func(t *testing.T) {
			first, _ := quietTerminal(20, 5)
			defer first.Close()
			first.print(c.output)
			second, p := moved(t, first)
			defer second.Close()
			c.input(second)
			waitFor(t, "the input", func() bool {
				p.mu.Lock()
				defer p.mu.Unlock()
				return len(p.typed) >= len(c.want)
			})
			if string(p.typed) != c.want {
				t.Errorf("the program gets %q, want %q", p.typed, c.want)
			}
		})
	}
}

// What a dead program left behind is still undone after a restart.
func TestStateKeepsOwners(t *testing.T) {
	cmd := exec.Command("/bin/true")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	dead := cmd.Process.Pid

	first, _ := quietTerminal(20, 5)
	defer first.Close()
	first.print("\x1b[?1002h\x1b[>1u\x1b[>4;2m")
	s := captured(t, first)
	s.MouseOwner, s.KittyOwners[0], s.OtherKeysOwner = dead, []int{0, dead}, dead
	p := &scriptedPty{open: true, stop: make(chan struct{})}
	second, err := newFromState(p, s)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if s := captured(t, second); s.MouseOwner != dead || !reflect.DeepEqual(s.KittyOwners[0], []int{0, dead}) || s.OtherKeysOwner != dead {
		t.Errorf("owners are %d, %v and %d, want %d", s.MouseOwner, s.KittyOwners, s.OtherKeysOwner, dead)
	}
	if second.HasMouseMode() {
		t.Error("the mouse mode of a dead program stays on")
	}
	second.SendKey('c', uv.ModCtrl, "")
	waitFor(t, "the key", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.typed) > 0
	})
	if string(p.typed) != "\x03" {
		t.Errorf("Ctrl+C sends %q", p.typed)
	}
}

// The lines of a paste still wait for the first prompt after a restart.
func TestStateKeepsStarting(t *testing.T) {
	first, _ := quietTerminal(20, 5)
	defer first.Close()
	first.promptUntil = time.Now().Add(time.Minute)
	for _, want := range []bool{true, false} {
		second, _ := moved(t, first)
		if got := second.Starting(); got != want {
			t.Errorf("starting: %v, want %v", got, want)
		}
		second.Close()
		first.print("\x1b[?2004h")
	}
}

func TestCaptureLeavesTerminalUsable(t *testing.T) {
	tr, p := quietTerminal(30, 6)
	defer tr.Close()
	tr.print("main\x1b[?1049h\x1b[2;4r\x1b[31mred\x1b[?2048h\x1b[?1h")
	waitFor(t, "the size report", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.typed) > 0
	})
	p.typed = nil
	text, gen := tr.CaptureBufferText(), tr.DirtyGen()
	before := captured(t, tr)
	if after := captured(t, tr); !reflect.DeepEqual(before, after) {
		t.Error("the state changes when it is read")
	}
	if tr.CaptureBufferText() != text || tr.DirtyGen() != gen {
		t.Error("the screen changes when the state is read")
	}
	tr.SendText("typed")
	waitFor(t, "the input", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.typed) >= 5
	})
	if string(p.typed) != "typed" {
		t.Errorf("the program got %q", p.typed)
	}
}

func TestDamagedStateIsRejected(t *testing.T) {
	first, _ := quietTerminal(20, 5)
	defer first.Close()
	good := captured(t, first)
	for name, damage := range map[string]func(*handover.Terminal){
		"no size":       func(s *handover.Terminal) { s.Cols = 0 },
		"huge":          func(s *handover.Terminal) { s.Cols, s.Rows = 1<<20, 1<<20 },
		"other size":    func(s *handover.Terminal) { s.Cols = 30 },
		"missing cells": func(s *handover.Terminal) { s.Emulator.Main.Cells = nil },
		"history": func(s *handover.Terminal) {
			s.History = []handover.Line{{Text: "a", Cols: 1, Runs: []handover.Run{{Count: 5, Bytes: 1, Width: 1, Cols: 1}}}}
		},
		"negative history": func(s *handover.Terminal) {
			s.History = []handover.Line{{Text: "a", Cols: 5, Runs: []handover.Run{{Count: -5, Bytes: 1, Width: 1, Cols: 1}}}}
		},
	} {
		s := good
		damage(&s)
		tr, err := newFromState(&scriptedPty{open: true, stop: make(chan struct{})}, s)
		if err == nil {
			tr.Close()
			t.Errorf("%s: accepted", name)
		}
	}
}
