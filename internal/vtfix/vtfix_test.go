package vtfix

import (
	"bytes"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/cvt"
	uv "github.com/charmbracelet/ultraviolet"
)

// reply writes query and returns what the emulator answers.
func reply(t *testing.T, emu *cvt.SafeEmulator, act func()) string {
	t.Helper()
	out := make(chan string, 1)
	go func() {
		buf := make([]byte, 256)
		n, _ := emu.Read(buf)
		out <- string(buf[:n])
	}()
	go act()
	select {
	case s := <-out:
		return s
	case <-time.After(2 * time.Second):
		t.Fatal("no reply")
		return ""
	}
}

func TestSyncedFrameStaysReadable(t *testing.T) {
	started := 0
	emu := cvt.NewSafeEmulator(20, 2)
	Install(emu, Options{SyncStart: func() { started++ }})
	emu.Write([]byte("old\x1b[?2026;25h\rnew"))
	if got := emu.CellAt(0, 0).Content; got != "n" {
		t.Errorf("cell = %q, want the live frame", got)
	}
	if got := emu.CursorPosition().X; got != 3 {
		t.Errorf("cursor x = %d, want 3", got)
	}
	if started != 1 {
		t.Errorf("SyncStart called %d times, want 1", started)
	}
	emu.Write([]byte("\x1b[?1049;2026h"))
	if !emu.IsAltScreen() {
		t.Error("mode set together with 2026 was lost")
	}
}

func TestSixelReportFollowsHost(t *testing.T) {
	for _, supported := range []bool{false, true} {
		emu := cvt.NewSafeEmulator(20, 2)
		Install(emu, Options{Sixel: func() bool { return supported }})
		da1 := reply(t, emu, func() { emu.Write([]byte("\x1b[c")) })
		if got := strings.Contains(da1, ";4;"); got != supported {
			t.Errorf("supported=%v: DA1 = %q", supported, da1)
		}
		attrs := reply(t, emu, func() { emu.Write([]byte("\x1b[?2;1;0S")) })
		if got := strings.HasPrefix(attrs, "\x1b[?2;0"); got != supported {
			t.Errorf("supported=%v: XTSMGRAPHICS = %q", supported, attrs)
		}
	}
}

func TestKeyEncoding(t *testing.T) {
	var owners KeyOwners
	fg, dead := 1, 0
	gone := func(pgid int) bool { return pgid == dead && pgid != 0 }
	emu := cvt.NewSafeEmulator(20, 2)
	Install(emu, Options{Keys: &owners, Foreground: func() int { return fg }})
	release := func() string {
		seq := owners.Orphaned(emu.IsAltScreen(), gone)
		emu.Write([]byte(seq))
		return seq
	}
	ctrlC := func() { emu.SendKey(uv.KeyPressEvent{Code: 'c', Mod: uv.ModCtrl}) }

	for enable, want := range map[string]string{
		"\x1b[=1u":   "\x1b[99;5u",
		"\x1b[>4;2m": "\x1b[27;5;99~",
	} {
		fg, dead = 1, 0
		emu.Write([]byte(enable))
		if seq := release(); seq != "" {
			t.Errorf("%q: encoding of a live program released with %q", enable, seq)
		}
		if got := reply(t, emu, ctrlC); got != want {
			t.Errorf("%q: Ctrl+C = %q, want %q", enable, got, want)
		}
		dead = 1
		release()
		if got := reply(t, emu, ctrlC); got != "\x03" {
			t.Errorf("%q: Ctrl+C after reset = %q", enable, got)
		}
	}
}

func TestKeyEncodingOwnersPerLevelAndScreen(t *testing.T) {
	const outer, inner = 10, 20
	for name, tt := range map[string]struct {
		events []any // int: the foreground process group from here on; string: output
		dead   []int
		want   string // Ctrl+C on the main screen
	}{
		"killed on the alternate screen":    {[]any{outer, "\x1b[>1u\x1b[?1049h"}, []int{outer}, "\x03"},
		"nested program popped, outer dead": {[]any{outer, "\x1b[>1u", outer, "\x1b[?1049h\x1b[>3u\x1b[<u\x1b[?1049l"}, []int{outer}, "\x03"},
		"next program pushed and popped":    {[]any{outer, "\x1b[>1u", inner, "\x1b[>1u\x1b[<u"}, []int{outer}, "\x03"},
		"child dead, outer alive":           {[]any{outer, "\x1b[>1u", inner, "\x1b[>1u"}, []int{inner}, "\x1b[99;5u"},
		"outer alive":                       {[]any{outer, "\x1b[>1u", inner, "\x1b[>1u\x1b[<u"}, []int{inner}, "\x1b[99;5u"},
	} {
		t.Run(name, func(t *testing.T) {
			var owners KeyOwners
			fg := 0
			emu := cvt.NewSafeEmulator(20, 2)
			Install(emu, Options{Keys: &owners, Foreground: func() int { return fg }})
			gone := func(pgid int) bool { return slices.Contains(tt.dead, pgid) }
			for _, e := range tt.events {
				switch e := e.(type) {
				case int:
					fg = e
				case string:
					emu.Write([]byte(e))
				}
			}
			emu.Write([]byte(owners.Orphaned(emu.IsAltScreen(), gone))) // a key on the screen the program left
			emu.Write([]byte("\x1b[?1049l"))
			emu.Write([]byte(owners.Orphaned(emu.IsAltScreen(), gone)))
			if got := reply(t, emu, func() { emu.SendKey(uv.KeyPressEvent{Code: 'c', Mod: uv.ModCtrl}) }); got != tt.want {
				t.Errorf("Ctrl+C = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestKeyReleasesAreNotPromised(t *testing.T) {
	var owners KeyOwners
	emu := cvt.NewSafeEmulator(20, 2)
	Install(emu, Options{Keys: &owners, Foreground: func() int { return 1 }})
	for enable, want := range map[string]string{"\x1b[>11u": "\x1b[?9u", "\x1b[=3u": "\x1b[?1u", "\x1b[>2u": "\x1b[?0u"} {
		if got := reply(t, emu, func() { emu.Write([]byte(enable + "\x1b[?u")) }); got != want {
			t.Errorf("%q: flags = %q, want %q", enable, got, want)
		}
	}
}

// sent returns what the program receives while act runs.
func sent(emu *cvt.SafeEmulator, act func()) string {
	const end = "\x00end"
	go func() {
		act()
		_, _ = io.WriteString(emu.InputPipe(), end)
	}()
	var got []byte
	for buf := make([]byte, 64); !bytes.HasSuffix(got, []byte(end)); {
		n, _ := emu.Read(buf)
		got = append(got, buf[:n]...)
	}
	return string(got[:len(got)-len(end)])
}

func TestOtherKeysLevel(t *testing.T) {
	level := 0
	emu := cvt.NewSafeEmulator(20, 2)
	Install(emu, Options{OtherKeys: func(n int) { level = n }})
	for _, seq := range []string{
		"\x1b[>4;1m", "\x1b[>4;2m", "\x1b[>4;3m", "\x1b[>1;0m", "\x1b[>1n", "\x1b[>4m",
		"\x1b[>4;2m", "\x1b[>4n", "\x1b[>4;2m", "\x1b[>m", "\x1b[>4;2m", "\x1b[!p", "\x1b[>4;2m", "\x1bc",
	} {
		emu.Write([]byte(seq))
		want := sent(emu, func() { emu.Write([]byte("\x1b[?4m")) })
		if got := fmt.Sprintf("\x1b[>4;%dm", level); got != want {
			t.Errorf("after %q: got %q, the emulator reports %q", seq, got, want)
		}
	}
}

func TestSendKeyLegacy(t *testing.T) {
	const alt, shift, ctrl = uv.ModAlt, uv.ModShift, uv.ModCtrl
	mods := []uv.KeyMod{0, ctrl, alt, shift, ctrl | shift, alt | shift, ctrl | alt}
	// "Legacy text keys" in the description of the kitty keyboard protocol.
	for code, want := range map[rune][]string{
		uv.KeyEnter:     {"\r", "\r", "\x1b\r", "\r", "\r", "\x1b\r", "\x1b\r"},
		uv.KeyEscape:    {"\x1b", "\x1b", "\x1b\x1b", "\x1b", "\x1b", "\x1b\x1b", "\x1b\x1b"},
		uv.KeyBackspace: {"\x7f", "\b", "\x1b\x7f", "\x7f", "\b", "\x1b\x7f", "\x1b\b"},
		uv.KeyTab:       {"\t", "\t", "\x1b\t", "\x1b[Z", "\x1b[Z", "\x1b\x1b[Z", "\x1b\t"},
		uv.KeySpace:     {" ", "\x00", "\x1b ", " ", "\x00", "\x1b ", "\x1b\x00"},
	} {
		emu := cvt.NewSafeEmulator(20, 2)
		for i, mod := range mods {
			key := uv.Key{Code: code, Mod: mod}
			if got := sent(emu, func() { SendKey(emu, key, 0) }); got != want[i] {
				t.Errorf("%s sends %q, want %q", key, got, want[i])
			}
		}
	}
}

// What the emulator encodes itself must stay as it is.
func TestSendKeyExtended(t *testing.T) {
	for level := range 3 {
		for flags := range 32 {
			emu := cvt.NewSafeEmulator(20, 2)
			fmt.Fprintf(emu, "\x1b[>4;%dm\x1b[>%du", level, flags)
			for _, code := range []rune{uv.KeyEnter, uv.KeyEscape, uv.KeyBackspace, uv.KeyTab, uv.KeySpace, uv.KeyHome, uv.KeyF5, 'b', '1', 'é'} {
				for mod := uv.KeyMod(0); mod < 8; mod++ {
					key := uv.Key{Code: code, Mod: mod}
					want := sent(emu, func() { emu.SendKey(uv.KeyPressEvent(key)) })
					got := sent(emu, func() { SendKey(emu, key, level) })
					added := want == "" || want == "\b" && got == "\x1b\b"
					if got != want && (!added || flags&1 != 0) {
						t.Errorf("level %d, flags %d: %s sends %q, want %q", level, flags, key, got, want)
					}
				}
			}
		}
	}
}

func TestEraseSaved(t *testing.T) {
	const text = "one\r\ntwo"
	tests := []struct {
		name   string
		in     []string
		saved  []string
		screen string
	}{
		{"erased screen is saved", []string{text, "\x1b[H\x1b[2J"}, []string{"one", "two"}, ""},
		{"screen, then saved lines", []string{text, "\x1b[H\x1b[2J\x1b[3J"}, nil, ""},
		{"saved lines, then screen", []string{text, "\x1b[3J\x1b[H\x1b[2J"}, nil, ""},
		{"split writes", []string{text, "\x1b[3J", "\x1b[H", "\x1b[2", "J"}, nil, ""},
		{"repeated", []string{text, "\x1b[3J\x1b[2J\x1b[3J\x1b[2J\x1b[2J"}, nil, ""},
		{"output in between", []string{text, "\x1b[3J!\x1b[2J"}, []string{"one", "two!"}, ""},
		{"output afterwards", []string{text, "\x1b[3J\x1b[2J\x1b[Hnew", "\x1b[2J"}, []string{"new"}, ""},
		{"only saved lines", []string{text, "\x1b[2J\x1b[Hnew\x1b[3J"}, nil, "new"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var saved []string
			emu := cvt.NewSafeEmulator(20, 3)
			Install(emu, Options{EraseSaved: func() { saved = nil }})
			emu.SetScrollbackSink(func(l uv.Line) { saved = append(saved, l.String()) })
			for _, s := range tt.in {
				emu.Write([]byte(s))
			}
			if !slices.Equal(saved, tt.saved) {
				t.Errorf("saved %q, want %q", saved, tt.saved)
			}
			if got := strings.TrimSpace(emu.String()); got != tt.screen {
				t.Errorf("screen shows %q, want %q", got, tt.screen)
			}
		})
	}
}

// Programs that ask for kitty graphics must fall back to something else.
func TestKittyGraphicsQueryIsNotAnswered(t *testing.T) {
	emu := cvt.NewSafeEmulator(20, 2)
	Install(emu, Options{})
	got := reply(t, emu, func() { emu.Write([]byte("\x1b_Gi=31,s=1,v=1,a=q,t=d,f=24;AAAA\x1b\\\x1b[5n")) })
	if got != "\x1b[0n" {
		t.Errorf("reply = %q", got)
	}
}
