package vtfix

import (
	"strings"
	"testing"
)

func TestControlsFirst(t *testing.T) {
	for _, tc := range []struct {
		output, want string // want is empty for output that stays as it is
		unfinished   int
	}{
		{output: "text\r\n\x1b[1;31mred\t\x1b[m\b\x1b7\n\x1b(0\r"},
		{output: "\x1b]2;title\x07\a\x1bPq\r\n~\x1b\\\n"},
		{output: "日\x1b[3雛\r"},
		{output: "\x1b[3\x18\r\x1b[4\x1a\r"},
		{output: "\x9b2\bD\x1b[2\x9b\bD"}, // an 8-bit CSI is none in UTF-8
		{output: "a\x1b[2\b\rDb\x1b(\n0c", want: "a\x1b\b\r\x1b[2Db\x1b\n\x1b(0c"},

		{output: "a\x1b", unfinished: 1},
		{output: "a\x1b[", unfinished: 2},
		{output: "a\x1b[?25;4", unfinished: 7},
		{output: "a\x1b[2 ", unfinished: 4},
		{output: "a\x1b(", unfinished: 2},
		{output: "\x1b[1\x1b[2", unfinished: 3},
		{output: "\x1b]2;title\x1b", unfinished: 1},
		{output: "\x1b[1\r", want: "\x1b\r\x1b[1", unfinished: 3},
		{output: "\x1b\n", want: "\x1b\n\x1b", unfinished: 1},
		{output: "\x1b[1m"},
		{output: "\x1b[1\x18"},
		{output: "\x1b]2;title"},
		{output: "\x1bP1;2"},
	} {
		if tc.want == "" {
			tc.want = tc.output
		}
		got, unfinished := ControlsFirst([]byte(tc.output))
		if string(got) != tc.want || unfinished != tc.unfinished {
			t.Errorf("%q becomes %q with %d bytes unfinished, want %q with %d",
				tc.output, got, unfinished, tc.want, tc.unfinished)
		}
	}
}

// Nearly all output has nothing to put in order.
func TestControlsFirstDoesNotCopy(t *testing.T) {
	output := []byte(strings.Repeat("plain text\r\n\x1b[38;2;1;2;3mcolored\x1b[m\t日本\r\n", 100) + "\x1b[4")
	if n := testing.AllocsPerRun(10, func() { ControlsFirst(output) }); n != 0 {
		t.Errorf("%v allocations", n)
	}
	if got, _ := ControlsFirst(output); &got[0] != &output[0] {
		t.Error("the output is copied")
	}
}
