package terminal

import (
	"fmt"
	"image/color"
	"math/rand"
	"strings"
	"testing"

	"charm.land/cvt"
	uv "github.com/charmbracelet/ultraviolet"
)

const blueBg, redBg = "\x1b[44m", "\x1b[41m"

// background returns one letter per column of a row: the first letter of the
// color, or a dot where there is none.
func background(row []ScreenCell) string {
	var sb strings.Builder
	for _, c := range row {
		switch c.Bg {
		case nil:
			sb.WriteByte('.')
		case cellColor(blueBg):
			sb.WriteByte('b')
		case cellColor(redBg):
			sb.WriteByte('r')
		default:
			sb.WriteByte('?')
		}
	}
	return sb.String()
}

// cellColor returns the color that the emulator gives a cell for a sequence.
func cellColor(sgr string) color.Color {
	emu := cvt.NewEmulator(1, 1)
	emu.Write([]byte(sgr + "x"))
	return emu.CellAt(0, 0).Style.Bg
}

func TestResizeKeepsColorBehindText(t *testing.T) {
	const reset = "\x1b[m"
	for name, tc := range map[string]struct {
		output     string
		cols, rows int // new size, from 10x4
		want       []string
	}{
		"other height":     {blueBg + "+ add\x1b[K" + reset + "\r\n$ ", 10, 6, []string{"bbbbbbbbbb", ".........."}},
		"narrower":         {blueBg + "+ add\x1b[K" + reset + "\r\n$ ", 7, 4, []string{"bbbbbbb", "......."}},
		"wider":            {blueBg + "+ add\x1b[K" + reset + "\r\n$ ", 13, 4, []string{"bbbbbbbbbbbbb", "............."}},
		"box":              {blueBg + "a   " + reset + "  \r\n$ ", 13, 4, []string{"bbbb.........", "............."}},
		"two colors":       {blueBg + "a  " + redBg + "  " + reset + "\r\n$ ", 8, 4, []string{"bbbrr...", "........"}},
		"empty row":        {blueBg + "\x1b[K" + reset + "\r\n$ ", 8, 4, []string{"bbbbbbbb", "........"}},
		"wide character":   {blueBg + "你\x1b[K" + reset + "\r\n$ ", 6, 4, []string{"b.bbbb", "......"}},
		"text wraps":       {blueBg + "abcdefgh\x1b[K" + reset + "\r\n$ ", 5, 4, []string{"bbbbb", "bbbbb", "....."}},
		"text fills a row": {blueBg + "abcdef\x1b[K" + reset + "\r\n$ ", 6, 4, []string{"bbbbbb", "......"}},
		"joined rows":      {blueBg + "abcdefghi    x\x1b[K" + reset + "\r\n$ ", 20, 4, []string{"bbbbbbbbbbbbbbbbbbbb", "...................."}},
		"below the text":   {"$ \r\n\r\n" + blueBg + "\x1b[K" + reset + "\x1b[H", 10, 3, []string{"..........", ".........."}},
	} {
		t.Run(name, func(t *testing.T) {
			term := childlessTerminal(t, 10, 4)
			term.safeEmuWrite([]byte(tc.output))
			term.Resize(tc.cols, tc.rows)
			rows, _, _ := term.SnapshotScreen()
			for y, want := range tc.want {
				if got := background(rows[y]); got != want {
					t.Errorf("row %d: background %q, want %q", y, got, want)
				}
			}
		})
	}
}

func TestResizeKeepsColorInHistory(t *testing.T) {
	term := childlessTerminal(t, 10, 6)
	term.safeEmuWrite([]byte(blueBg + "+ add\x1b[K\x1b[m\r\n" + strings.Repeat("line\r\n", 4) + "$ "))
	term.Resize(8, 3)
	if n := term.ScrollbackLen(); n != 3 {
		t.Fatalf("%d lines in the history, want 3", n)
	}
	if got := background(term.ScrollbackLine(2)); got != "bbbbbbbb" {
		t.Errorf("background %q", got)
	}
}

// Color must not have any influence on where the text goes.
func TestResizeWithColorMovesTextLikeWithout(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	parts := []string{"a", "word ", "你", "é", "👩\u200d💻", " ", "     ", "\r\n", "\r\n", "\r", "\x1b[K", "\x1b[1K", "\x1b[J", "\x1b[A", "\x1b[3C", "\x1b[H", "\x1b[4m_\x1b[24m"}
	colored := 0
	for i := range 1000 {
		var out strings.Builder
		for range rng.Intn(40) {
			out.WriteString([]string{"", "", blueBg, redBg, "\x1b[49m"}[rng.Intn(5)])
			out.WriteString(parts[rng.Intn(len(parts))])
		}
		var history [2][]string
		var emus [2]*scrollEmulator
		cols, rows := 2+rng.Intn(12), 1+rng.Intn(6)
		for n := range emus {
			emus[n] = newScrollEmulator(cvt.NewSafeEmulator(cols, rows), func(line uv.Line, cols int) {
				history[n] = append(history[n], compactLine(line, cols).String())
			})
			emus[n].Write([]byte(out.String()))
		}
		for range 3 {
			cols, rows := 2+rng.Intn(12), 1+rng.Intn(6)
			emus[0].Resize(cols, rows)
			emus[1].cols = cols
			emus[1].SafeEmulator.Resize(cols, rows)
			got := fmt.Sprintf("%q %q %v", history[0], emus[0].TextLines(), emus[0].CursorPosition())
			want := fmt.Sprintf("%q %q %v", history[1], emus[1].TextLines(), emus[1].CursorPosition())
			if got != want {
				t.Fatalf("case %d: %q to %dx%d:\n%s\nwithout colors:\n%s", i, out.String(), cols, rows, got, want)
			}
			for y := range rows {
				for x := range cols {
					c := emus[0].Emulator.CellAt(x, y)
					if c.Style.UnderlineColor != nil {
						t.Fatalf("case %d: mark left at %d,%d", i, x, y)
					}
					if isErased(c) && c.Style.Bg != nil {
						colored++
					}
				}
			}
		}
		emus[0].Close()
		emus[1].Close()
	}
	if colored < 1000 {
		t.Errorf("only %d colored cells left to look at", colored)
	}
}
