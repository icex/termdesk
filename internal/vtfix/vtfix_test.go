package vtfix

import (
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
	var on bool
	emu := cvt.NewSafeEmulator(20, 2)
	Install(emu, Options{KeyEncoding: func(v bool) { on = v }})
	ctrlC := func() { emu.SendKey(uv.KeyPressEvent{Code: 'c', Mod: uv.ModCtrl}) }

	for enable, want := range map[string]string{
		"\x1b[>1u":   "\x1b[99;5u",
		"\x1b[=1u":   "\x1b[99;5u",
		"\x1b[>4;2m": "\x1b[27;5;99~",
	} {
		emu.Write([]byte(enable))
		if !on {
			t.Errorf("%q not reported", enable)
		}
		if got := reply(t, emu, ctrlC); got != want {
			t.Errorf("%q: Ctrl+C = %q, want %q", enable, got, want)
		}
		emu.Write([]byte(ResetKeyEncoding))
		if on {
			t.Errorf("%q: reset not reported", enable)
		}
		if got := reply(t, emu, ctrlC); got != "\x03" {
			t.Errorf("%q: Ctrl+C after reset = %q", enable, got)
		}
	}
}
