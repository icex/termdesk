package session

import (
	"context"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
	"time"

	uv "github.com/charmbracelet/ultraviolet"
)

func TestInputStream(t *testing.T) {
	for _, tt := range []struct {
		name, input   string
		pasting, torn bool
	}{
		{"nothing", "", false, false},
		{"text", "ls é漢\r", false, false},
		{"half a character", "\xe6\xbc", false, true},
		{"arrow key", "\x1b[A", false, false},
		{"half an arrow key", "\x1b[", false, true},
		{"escape", "\x1b", false, true},
		{"F1", "\x1bOP", false, false},
		{"half of F1", "\x1bO", false, true},
		{"mouse", "\x1b[<35;10;20M", false, false},
		{"half a mouse report", "\x1b[<35;1", false, true},
		{"color report", "\x1b]11;rgb:1/2/3\x1b\\", false, false},
		{"half a color report", "\x1b]11;rgb:1/2", false, true},
		{"color report that stops inside of its end", "\x1b]11;rgb:1/2/3\x1b", false, true},
		{"paste", "\x1b[200~text\r\x1b[201~", false, false},
		{"half a paste", "\x1b[200~text\r", true, false},
		{"paste that stops inside of a character", "\x1b[200~\xe6", true, true},
		{"paste that stops inside of its end", "\x1b[200~text\x1b[201", true, true},
		{"typed after a paste", "\x1b[200~text\x1b[201~k", false, false},
		{"second paste", "\x1b[200~1\x1b[201~\x1b[200~2", true, false},
	} {
		for split := range len(tt.input) + 1 {
			var in inputStream
			in.track([]byte(tt.input[:split]))
			in.track([]byte(tt.input[split:]))
			if in.pasting != tt.pasting || in.torn() != tt.torn {
				t.Errorf("%s, split at %d: pasting %v, torn %v", tt.name, split, in.pasting, in.torn())
			}
		}
	}
}

// Escape may be a key or the start of one. Like the app, wait for the rest, but not
// for long, and take what follows for something of its own.
func TestInputStreamDoesNotWaitForever(t *testing.T) {
	for _, start := range []string{"\x1b", "\x1b]", "\x1bO", "\xc3"} {
		var in inputStream
		in.track([]byte(start))
		if !in.torn() {
			t.Errorf("%q: the rest is not waited for", start)
		}
		time.Sleep(keyTimeout + 10*time.Millisecond)
		if in.torn() {
			t.Errorf("%q: still waiting", start)
		}
		in.track([]byte("k"))
		if in.torn() {
			t.Errorf("%q: the next key passes for the rest", start)
		}
		if got := appEvents(t, start+inputEnd); got[len(got)-1] != appEvents(t, inputEnd)[0] {
			t.Errorf("%q: the app does not notice the end of the input: %#v", start, got)
		}
	}
}

// The end of the server is the end of all programs, so no input may cause that. The
// decoder reads past the end of the 8-bit form of an old mouse report.
func TestInputStreamSurvivesGarbage(t *testing.T) {
	for n := range 64 {
		var in inputStream
		in.track([]byte(strings.Repeat("k", n) + "\x9bM\n] "))
		in.track([]byte("\x1b[200~"))
		if !in.pasting {
			t.Errorf("after %d keys: the paste is not noticed", n)
		}
	}
}

// appEvents returns what the app gets for its whole input.
func appEvents(t *testing.T, input string) (events []uv.Event) {
	t.Helper()
	ch := make(chan uv.Event)
	ended := make(chan error, 1)
	go func() {
		ended <- uv.NewTerminalReader(strings.NewReader(input), "xterm-256color").StreamEvents(context.Background(), ch)
		close(ch)
	}()
	for event := range ch {
		events = append(events, event)
	}
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	return events
}

// If the input is interrupted where it may be, and what follows goes to another
// app, both together must get the same as one app alone.
func TestInterruptedInputKeepsItsMeaning(t *testing.T) {
	mark := appEvents(t, inputEnd)
	if len(mark) != 1 {
		t.Fatalf("the end of the input is read as %#v", mark)
	}
	for _, input := range []string{
		"ls -l é漢\r\x03\x7f\t",
		"a\x1b[A\x1b[1;5C\x1bOPb\x1b[15~\x1bx\x1b[27;2;13~\x1b[97;5u",
		"\x1b[<35;10;20M\x1b[<0;10;20m\x1b[I\x1b[O",
		"\x1b]11;rgb:11/22/33\x1b\\k\x1b]52;c;aGk=\x07k\x1bP1$r0m\x1b\\k\x1b_Gi=1;OK\x1b\\k\x1b[?62;4ck",
		"a\x1b[200~one\rtwo\ttab é漢\x1b[201~b",
		"\x1b[200~\x1b[201~\x1b[200~second\x1b[201~",
		"\x1b[200~x\x1b\x1b[31mred\x1b[A\x1b[200~\x03\x1b\x1b[201~k",
	} {
		want, interrupted := appEvents(t, input), 0
		for split := range len(input) + 1 {
			var in inputStream
			in.track([]byte(input[:split]))
			if in.pasting || in.torn() {
				continue
			}
			interrupted++
			before := appEvents(t, input[:split]+inputEnd)
			if len(before) == 0 || !reflect.DeepEqual(before[len(before)-1], mark[0]) {
				t.Errorf("%q, interrupted at %d: the end is not noticed: %#v", input, split, before)
				continue
			}
			if got := append(before[:len(before)-1], appEvents(t, input[split:])...); !reflect.DeepEqual(got, want) {
				t.Errorf("%q, interrupted at %d:\n got %#v\nwant %#v", input, split, got, want)
			}
		}
		if interrupted < 3 {
			t.Errorf("%q can be interrupted at %d places", input, interrupted)
		}
	}
}

// Some terminals leave sequences in a paste, and the app has its own idea of where
// that ends. It would take the mark for the end of the input as a part of the paste.
func TestStrangePastesEndLikeInTheApp(t *testing.T) {
	parts := []string{
		"\x1b[200~", "\x1b[200~", "\x1b[201~", "\x1b[201~", "\x1b", "[", "201~", "\x1b[A", "\x1bO", "A", "\x1b]", "\x1b]0;t",
		"\x1bP", "\x1b_G", "\x1b\\", "\a", "\x18", "x", "\r", "é", "\xc3", "\x9b", "\x90", "\x9c", ";1", "$",
	}
	mark := appEvents(t, inputEnd)[0]
	random := rand.New(rand.NewPCG(1, 2))
	pasting := map[bool]int{}
	for range 20000 {
		var input string
		var in inputStream
		for range 1 + random.IntN(8) {
			part := parts[random.IntN(len(parts))]
			input += part
			in.track([]byte(part))
		}
		if in.torn() {
			continue
		}
		pasting[in.pasting]++
		got := appEvents(t, input+inputEnd)
		if noticed := len(got) > 0 && reflect.DeepEqual(got[len(got)-1], mark); noticed == in.pasting {
			t.Errorf("%q: pasting %v, the app gets %#v", input, in.pasting, got)
		}
	}
	if pasting[true] < 1000 || pasting[false] < 1000 {
		t.Errorf("only checked %v", pasting)
	}
}
