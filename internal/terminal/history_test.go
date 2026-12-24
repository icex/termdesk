package terminal

import (
	"fmt"
	"image/color"
	"math/rand/v2"
	"reflect"
	"runtime"
	"strings"
	"testing"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

// print shows text the way a program would.
func print(tr *Terminal, text string) {
	tr.safeEmuWrite([]byte(strings.ReplaceAll(text, "\n", "\r\n")))
}

func TestSavedTextRestoresTheSameHistory(t *testing.T) {
	const text = "你好世界 ok\ncafe\u0301 👍🏽!\n\n  indented\nplain\nvisible 你好\nlast"
	tr := newScriptedTerminal(t, &scriptedPty{open: true}, 30, 3)
	print(tr, text)
	if got := tr.CaptureFullBuffer(100); got != text {
		t.Fatalf("saved %q, want %q", got, text)
	}
	restored := newScriptedTerminal(t, &scriptedPty{open: true}, 30, 3)
	restored.RestoreBuffer(text)
	if got := restored.CaptureFullBuffer(100); got != text {
		t.Errorf("restored %q, want %q", got, text)
	}
	if got, want := restored.ScrollbackLen(), tr.ScrollbackLen(); got != want {
		t.Fatalf("restored history has %d lines, want %d", got, want)
	}
	for i := range tr.ScrollbackLen() {
		if got, want := restored.ScrollbackLine(i), tr.ScrollbackLine(i); !reflect.DeepEqual(got, want) {
			t.Errorf("history line %d is\n%v, want\n%v", i, got, want)
		}
	}
}

func TestRestoreIntoNarrowerWindowKeepsAllText(t *testing.T) {
	text := strings.Repeat("a", 25) + "\n" + strings.Repeat("b", 25) + "\n" + strings.Repeat("c", 25)
	tr := newScriptedTerminal(t, &scriptedPty{open: true}, 10, 3)
	tr.RestoreBuffer(text)
	got := strings.ReplaceAll(tr.CaptureFullBuffer(100), "\n", "")
	if want := strings.ReplaceAll(text, "\n", ""); got != want {
		t.Errorf("restored %q, want %q", got, want)
	}
}

// plainCells is what a history line has to look like to its readers.
func plainCells(line uv.Line, width int) []ScreenCell {
	cells := make([]ScreenCell, width)
	for i := range cells {
		cells[i] = ScreenCell{Content: " ", Width: 1}
		if i < len(line) {
			c := line[i]
			cells[i] = ScreenCell{Content: c.Content, Width: int8(c.Width), Fg: c.Style.Fg, Bg: c.Style.Bg, Attrs: c.Style.Attrs}
		}
	}
	return cells
}

func TestHistoryKeepsEveryCell(t *testing.T) {
	rnd := rand.New(rand.NewPCG(1, 2))
	colors := []color.Color{nil, nil, nil, ansi.Red, ansi.IndexedColor(200), color.RGBA{1, 2, 3, 255}, color.RGBA{1, 2, 4, 255}, color.Black}
	contents := []uv.Cell{
		{Content: "a", Width: 1}, {Content: "b", Width: 1}, {Content: " ", Width: 1}, {Content: "─", Width: 1},
		{Content: "e\u0301", Width: 1}, {Content: "你", Width: 2}, {Content: "👍🏽", Width: 2}, {Content: "⸻", Width: 3},
		{Content: "\u0301", Width: 0}, {Content: "", Width: 0}, {Content: "", Width: 1}, {Content: strings.Repeat("\u0301", 40000), Width: 1},
	}
	const cols = 40
	tr := newScriptedTerminal(t, &scriptedPty{open: true}, cols, 5)
	var want [][]ScreenCell
	for n := range 2000 {
		var line uv.Line
		var style uv.Style
		for len(line) < rnd.IntN(cols+5) {
			if rnd.IntN(4) == 0 {
				style = uv.Style{Fg: colors[rnd.IntN(len(colors))], Bg: colors[rnd.IntN(len(colors))], Attrs: uint8(rnd.IntN(4))}
			}
			c := contents[rnd.IntN(len(contents)-1)]
			if n%100 == 0 {
				c = contents[rnd.IntN(len(contents))]
			}
			c.Style = style
			for range rnd.IntN(5) + 1 {
				line = append(line, c)
				if rnd.IntN(10) > 0 { // sometimes the rest of a wide character is missing
					line = append(line, make(uv.Line, max(0, c.Width-1))...)
				}
			}
		}
		tr.appendScrolledLine(line, cols)
		want = append(want, plainCells(line, cols))
		clear(line) // the emulator reuses its lines
	}
	for i, w := range want {
		got := tr.ScrollbackLine(len(want) - 1 - i)
		if len(got) != cols {
			t.Fatalf("line %d has %d cells, want %d", i, len(got), cols)
		}
		for x := range got {
			if got[x] != w[x] {
				t.Fatalf("line %d has %.100v in column %d, want %.100v", i, got[x], x, w[x])
			}
		}
	}
}

func TestHistoryKeepsNewestLines(t *testing.T) {
	tr := newScriptedTerminal(t, &scriptedPty{open: true}, 20, 5)
	tr.scrollCap = 100
	for n := range 250 {
		tr.appendScrolledLine(uv.Line{{Content: string(rune('0' + n%10)), Width: 1}, {Content: string(rune('A' + n/10)), Width: 1}}, 20)
		if got := tr.ScrollbackLen(); got != min(n+1, 100) {
			t.Fatalf("history has %d lines after %d", got, n+1)
		}
		for _, off := range []int{0, min(n, 99)} {
			line := tr.ScrollbackLine(off)
			if want := string(rune('0'+(n-off)%10)) + string(rune('A'+(n-off)/10)); line[0].Content+line[1].Content != want {
				t.Fatalf("after %d lines, line %d is %v, want %s", n+1, off, line[:2], want)
			}
		}
	}
	if tr.ScrollbackLine(100) != nil || tr.ScrollbackLine(-1) != nil {
		t.Error("got lines outside of the history")
	}
}

func TestHistoryIsCompact(t *testing.T) {
	heap := func() int64 {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	tr := newScriptedTerminal(t, &scriptedPty{open: true}, 200, 50)
	before := heap()
	for range 10050 {
		print(tr, "\x1b[32mok\x1b[0m   example.com/some/package   0.123s\n")
	}
	if used := heap() - before; used > 10<<20 {
		t.Errorf("%d history lines of 40 characters take %d MB", tr.ScrollbackLen(), used>>20)
	}
	runtime.KeepAlive(tr)
}

func TestClearErasesHistory(t *testing.T) {
	for name, clear := range map[string]string{
		"clear":     "\x1b[H\x1b[2J\x1b[3J",
		"old clear": "\x1b[3J\x1b[H\x1b[2J", // ncurses before 6.1, as on older servers
	} {
		tr := newScriptedTerminal(t, &scriptedPty{open: true}, 40, 5)
		// Programs that print everything again after it must not add copies.
		for range 3 {
			print(tr, clear+strings.Repeat("transcript\n", 30))
		}
		if got := strings.Count(tr.CaptureFullBuffer(1000), "transcript"); got != 30 {
			t.Errorf("%s: found %d lines, want the last 30", name, got)
		}
		print(tr, clear)
		if got := tr.CaptureFullBuffer(1000); tr.ScrollbackLen() != 0 || strings.TrimSpace(got) != "" {
			t.Errorf("%s: %d lines of history left: %q", name, tr.ScrollbackLen(), got)
		}
	}
}

func TestResizeKeepsAllOutput(t *testing.T) {
	const start, end = "\x1b[?1049h\x1b[2Jfull-screen program", "\x1b[?1049l"
	squeeze := func(s string) string { return strings.Join(strings.Fields(s), "") }
	for seed := range uint64(20) {
		rnd := rand.New(rand.NewPCG(seed, 0))
		size := func() (cols, rows int) { return 10 + rnd.IntN(120), 3 + rnd.IntN(40) }
		tr := newScriptedTerminal(t, &scriptedPty{open: true}, 80, 24)
		var want string
		for n := range 20 {
			var out strings.Builder
			for i := range rnd.IntN(30) {
				fmt.Fprintf(&out, "%d.%d:%s\n", n, i, strings.Repeat("x你 ", rnd.IntN(60)))
			}
			want += out.String()
			print(tr, out.String()+"$ ")
			want += "$ "
			alt := rnd.IntN(3) == 0
			if alt {
				print(tr, start)
			}
			for range rnd.IntN(4) {
				tr.Resize(size())
			}
			if alt {
				print(tr, end)
			}
			if got := tr.CaptureFullBuffer(100000); squeeze(got) != squeeze(want) {
				t.Fatalf("seed %d, step %d, %dx%d: screen and history hold\n%s\nwant\n%s", seed, n, tr.Width(), tr.Height(), got, want)
			}
		}
	}
}
