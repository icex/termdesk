package vtrep

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/vt"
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
		{"nothing printed", []string{"\x1b[5bz"}, "z"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			emu := vt.NewSafeEmulator(20, 2)
			Install(emu)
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
