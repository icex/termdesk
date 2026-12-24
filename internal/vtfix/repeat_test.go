package vtfix

import (
	"strings"
	"testing"

	"charm.land/cvt"
)

func TestRepeat(t *testing.T) {
	tests := []struct {
		name string
		in   []string
		want string
	}{
		{"ascii", []string{"a\x1b[3bz"}, "aaaaz"},
		{"box drawing after ascii", []string{"e\r─\x1b[9bz"}, "──────────z"},
		{"split writes", []string{"e\r─", "\x1b[", "4", "b", "é"}, "─────é"},
		{"style between char and repeat", []string{"e\r─\x1b[31m\x1b[2b"}, "───"},
		{"default count", []string{"e\r─\x1b[b"}, "──"},
		{"wide", []string{"e\r界\x1b[2bz"}, "界界界z"},
		{"emoji cluster", []string{"e\r👩\u200d💻\x1b[2bz"}, "👩\u200d💻👩\u200d💻👩\u200d💻z"},
		{"dec line drawing", []string{"\x1b(0q\x1b[3b\x1b(Bz"}, "────z"},
		{"fills row exactly", []string{"e\r─\x1b[19b"}, strings.Repeat("─", 20)},
		{"sequence follows", []string{"e\r─\x1b[2b\x1b[1;10Hz"}, "───      z"},
		{"inside synchronized output", []string{"\x1b[?2026he\r─\x1b[9b\x1b[?2026l"}, "──────────"},
		{"nothing printed", []string{"\x1b[5bz"}, "z"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			emu := cvt.NewSafeEmulator(20, 2)
			Install(emu, Options{})
			for _, s := range tt.in {
				if _, err := emu.Write([]byte(s)); err != nil {
					t.Fatal(err)
				}
			}
			got := strings.TrimRight(emu.String(), " \n")
			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRepeatIgnoresOversizedCluster(t *testing.T) {
	emu := cvt.NewSafeEmulator(20, 2)
	Install(emu, Options{})
	cluster := "é" + strings.Repeat("\u0301", 5000)
	if _, err := emu.Write([]byte(cluster + "\x1b[65535bz")); err != nil {
		t.Fatal(err)
	}
	if got, limit := len(emu.String()), 2*len(cluster); got > limit {
		t.Errorf("screen holds %d bytes, want at most %d", got, limit)
	}
}

func TestRepeatDoesNotMergeClusters(t *testing.T) {
	for _, char := range []string{"\u1100", "👩\u200d"} {
		emu := cvt.NewSafeEmulator(20, 2)
		Install(emu, Options{})
		if _, err := emu.Write([]byte(char + strings.Repeat("\x1b[40b", 5))); err != nil {
			t.Fatal(err)
		}
		for y := range 2 {
			for x := range 20 {
				if c := emu.CellAt(x, y); c != nil && len(c.Content) > len(char) {
					t.Fatalf("%q: cell %d,%d grew to %d bytes", char, x, y, len(c.Content))
				}
			}
		}
	}
}
