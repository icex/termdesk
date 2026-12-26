package terminal

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/icex/termdesk/internal/handover"
)

// shown returns the rows of the screen without the blanks at their ends.
func shown(term *Terminal) string {
	rows := strings.Split(term.CaptureBufferText(), "\n")
	for y, row := range rows {
		rows[y] = strings.TrimRight(row, " ")
	}
	return strings.TrimRight(strings.Join(rows, "\n"), "\n")
}

// A control character in the middle of a sequence has its effect at once, and the
// sequence goes on after it.
func TestControlCharacterInSequence(t *testing.T) {
	for _, tc := range []struct{ name, output, want string }{
		{"backspace", "abc\x1b[2\bDx", "xbc"},
		{"carriage return", "abc\x1b[\r2Cx", "abx"},
		{"vertical tab", "abc\x1b[2\vAx", "abcx"},
		{"tab", "abc\x1b[\t2;3Hx", "abc\n  x"},
		{"new line", "abc\x1b[3\r\nGx", "abc\n  x"},
		{"after the prefix", "\x1b[?\r7labcdefghijkl", "abcdefghil"},
		{"after the intermediate", "abc\x1b[2 \b@x", "c x"},
		{"character set", "abc\x1b(\b0qq", "ab──"},
		{"directly after ESC", "abc\x1b\bDx", "abc\n  x"},
		{"several", "abc\x1b\r[\n1\t;\b1\nHx", "xbc"},
		{"with DEL", "abc\x1b[2\x7f\bDx", "xbc"},
		{"end of a title", "abc\x1b]2;title\x1b\b\\x", "abx"},
		{"title broken off by the sequence", "abc\x1b]2;title\x1b[2\bDx", "xbc"},
		{"broken off by ESC", "abc\x1b[2\b\x1b[Cx", "abcx"},
		{"broken off by CAN", "abc\x1b[2\b\x18Dx", "abDx"},
		{"broken off by SUB", "abc\x1b[2\b\x1aDx", "abDx"},
		{"broken off by a character", "abc\x1b[2\bébc", "abébc"},
		// In UTF-8 雛 ends in 9B, the 8-bit CSI. Its second column is read as a blank.
		{"byte 9B in a character", "雛2\bDx\x1b[1\bDy", "雛 yx"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check := func(how string, reads ...[]byte) {
				term, _ := quietTerminal(10, 5)
				defer term.Close()
				for _, read := range reads {
					term.print(string(read))
				}
				if got := shown(term); got != tc.want {
					t.Fatalf("%q %s: the screen shows %q, want %q", tc.output, how, got, tc.want)
				}
			}
			output := []byte(tc.output)
			check("in one read", output)
			check("byte by byte", slices.Collect(slices.Chunk(output, 1))...)
			for cut := 1; cut < len(output); cut++ {
				check(fmt.Sprintf("cut at %d", cut), output[:cut], output[cut:])
			}
		})
	}
}

// outputWithControls returns random output with control characters in its sequences,
// and what it means: the same with those characters in front of their sequences.
// The first at[i] bytes of that are due after i bytes of the output.
func outputWithControls(rnd *rand.Rand) (output, meaning []byte, at []int) {
	pick := func(from ...string) string { return from[rnd.IntN(len(from))] }
	at = []int{0}
	for range 5 + rnd.IntN(25) {
		if rnd.IntN(3) == 0 {
			text := pick("a", "Bc", "D", "7", " ", ";", "[", "~", "é", "─", "日", "雛", "\r\n", "\b", "\t", "one more")
			output, meaning = append(output, text...), append(meaning, text...)
			for len(at) <= len(output) {
				at = append(at, len(at)-len(output)+len(meaning))
			}
			continue
		}

		number := rnd.IntN(12)
		sequence := pick(
			fmt.Sprintf("\x1b[%d%s", number, pick(strings.Split("ABCDEFGHIJKLMPSTXZabde`", "")...)),
			fmt.Sprintf("\x1b[%d;%d%s", rnd.IntN(8), number, pick("H", "f", "r", "s")),
			fmt.Sprintf("\x1b[%s;3%dm", pick("1", "4:3", "7", "48;5;20", "38;2;1;2;3"), number%8),
			fmt.Sprintf("\x1b[?%s", pick("7h", "7l", "6h", "6l", "25h", "25l", "69h", "69l", "1049h", "1049l", "2J", "1K")),
			fmt.Sprintf("\x1b[%d%s", number, pick(" @", " A", "'}", "'~", " q", "$z", "!p")),
			"\x1b"+pick("7", "8", "D", "E", "M", "H", "=", ">", "(0", "(B", ")0", "#8", "6", "9"),
			"\x1b["+pick("m", "H", "J", "K", "4h", "4l", "20h", "20l", "3g"),
		)
		for i := range len(sequence) {
			if i > 0 {
				for rnd.IntN(4) == 0 {
					c := "\x00\x05\a\b\t\n\v\f\r\x0e\x0f\x11\x16\x19\x1c\x1f"[rnd.IntN(16)]
					output, meaning = append(output, c), append(meaning, c)
					at = append(at, len(meaning))
				}
			}
			output = append(output, sequence[i])
			at = append(at, len(meaning))
		}
		meaning = append(meaning, sequence...)
		at[len(output)] = len(meaning)
	}
	return output, meaning, at
}

func TestControlCharactersAnywhere(t *testing.T) {
	rnd := rand.New(rand.NewPCG(1, 2))
	for range 400 {
		output, meaning, at := outputWithControls(rnd)
		func() {
			got, _ := quietTerminal(20, 6)
			defer got.Close()
			want, _ := quietTerminal(20, 6)
			defer want.Close()
			state := func(term *Terminal) handover.Terminal {
				s, err := term.CaptureState()
				if err != nil {
					t.Fatal(err)
				}
				s.Unfinished, s.Emulator.Unfinished = nil, nil
				return s
			}
			for start, end := 0, 0; end < len(output); start = end {
				end = min(start+1+rnd.IntN(1+rnd.IntN(len(output))), len(output))
				got.print(string(output[start:end]))
				want.print(string(meaning[at[start]:at[end]]))
				if g, w := state(got), state(want); !reflect.DeepEqual(g, w) {
					t.Fatalf("after %q, then %q:\n got %q\nwant %q as after %q",
						output[:start], output[start:end], shown(got), shown(want), meaning[:at[end]])
				}
			}
		}()
	}
}

// A sequence waits for its end, but a program that never ends one takes no memory.
func TestLongSequence(t *testing.T) {
	term, _ := quietTerminal(10, 5)
	defer term.Close()
	zeros := strings.Repeat("0", 500)
	term.print("abc\x1b[" + zeros)
	term.print("\b2Dx")
	if got := shown(term); got != "xbc" {
		t.Errorf("after a sequence of 500 digits the screen shows %q, want xbc", got)
	}
	term.print("\x1b[31m\x1b[")
	for range 1000 {
		term.print(zeros)
		if n := len(term.heldTail); n > maxHeldSequence {
			t.Fatalf("%d bytes wait for the end of a sequence", n)
		}
	}
	term.print("my")
	if cell := term.emu.CellAt(1, 0); cell.Content != "y" || cell.Style.Fg != nil {
		t.Errorf("after an endless sequence %q is written in the color %v, want y without color", cell.Content, cell.Style.Fg)
	}
}

// Output in another encoding, such as Latin-1, has bytes that announce a longer
// character in UTF-8. What comes behind them is still text, or a sequence.
func TestBrokenCharacters(t *testing.T) {
	type testCase struct{ name, output, want string }
	tests := []testCase{
		{"end of a line", "caf\xe9\r\nnext", "caf�\nnext"},
		{"before a color", "caf\xe9\x1b[31mred", "caf�red"},
		{"in a word", "r\xe9sum\xe9 ok", "r�sum� ok"},
		{"two of three bytes", "\xe2\x94\x1b[31mred", "�red"},
		{"three of four bytes", "\xf0\x9f\x98x", "�x"},
		{"before a character", "\xe2\x94é│x", "�é│x"},
		{"before another one", "\xe9\xe8\xf1x", "���x"},
		{"half of a surrogate pair", "\xed\xa0\x80x", "�x"},
		{"surrogate pair, last byte 90", "\xed\xa0\xbd\xed\xb8\x90x", "��x"},
		{"surrogate pair, last byte 9B", "\xed\xa0\xbd\xed\xb8\x9b31mx", "��31mx"},
		{"surrogate pair, last byte 9D", "\xed\xa0\xbd\xed\xb8\x9dx", "��x"},
		{"longer than necessary", "\xe0\x80\x80x", "�x"},
		{"longer than necessary, never valid", "\xc0\x80x", "��x"},
		{"five bytes, never valid", "\xf8\x88\x80\x80\x80x", "�����x"},
		{"last byte 90, the 8-bit DCS", "\xf0\x9f\x90x", "�x"},
		{"last byte 9B, the 8-bit CSI", "\xe2\x9b31mx", "�31mx"},
		{"last byte 90 before digits", "\xe2\x9012;x", "�12;x"},
		{"8-bit CSI", "\x9b2Cx", "�2Cx"},
		{"ťuhýk, which begins like an OSC", "\x9duh\xfdk\r\nnext", "�uh�k\nnext"},
		{"新 in Shift-JIS, like a DCS", "\x90V\r\nnext", "�V\nnext"},
		{"a DCS that is no image", "\x901;2x", "�1;2x"},
		{"a sixel image", "a\x900;1q#0~\x9cb", "ab"},
		{"a sixel image after an arrow", "←\x90q#0~\x9cb", "←b"},
		{"in a title", "\x1b]2;caf\xe9\x07x", "x"},
		{"correct", "é─日x", "é─日 x"}, // the second column is read as a blank
	}
	for b := 0x80; b <= 0xff; b++ {
		if b == 0x9c {
			continue // it ends strings
		}
		tests = append(tests, testCase{fmt.Sprintf("byte %X", b), "a" + string([]byte{byte(b)}) + "bcd\r\nnext", "a�bcd\nnext"})
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for cut := range len(tc.output) {
				term, _ := quietTerminal(10, 5)
				term.print(tc.output[:cut])
				term.print(tc.output[cut:])
				got, title := shown(term), term.Title()
				term.Close()
				if got != tc.want {
					t.Fatalf("%q cut at %d: the screen shows %q, want %q", tc.output, cut, got, tc.want)
				}
				if hasTitle := strings.HasPrefix(tc.output, "\x1b]2;"); title != "" && !hasTitle || title != "caf�" && hasTitle {
					t.Fatalf("%q cut at %d: the title is %q", tc.output, cut, title)
				}
			}
		})
	}
}
