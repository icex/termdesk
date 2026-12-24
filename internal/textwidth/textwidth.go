// Package textwidth measures text in screen columns like the terminal emulator,
// Bubble Tea and Lip Gloss do. Libraries disagree about emoji, combining marks
// and the scripts of South and Southeast Asia, and a character that is counted
// differently displaces the rest of its row.
package textwidth

import (
	"iter"
	"sync/atomic"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
)

// Clusters splits a text into the characters a reader sees, which can consist of
// several code points, and gives the number of columns that each takes.
func Clusters(s string) iter.Seq2[string, int] {
	return func(yield func(string, int) bool) {
		for rest := s; rest != ""; {
			cluster, width := ansi.FirstGraphemeCluster(rest, ansi.GraphemeWidth)
			if !yield(cluster, width) {
				return
			}
			rest = rest[len(cluster):]
		}
	}
}

// String returns the number of columns that a text takes.
func String(s string) int {
	total := 0
	for _, width := range Clusters(s) {
		total += width
	}
	return total
}

// Truncate shortens a text to at most width columns. A text that is cut ends
// with tail, if there is room for it.
func Truncate(s string, width int, tail string) string {
	if String(s) <= width {
		return s
	}
	if String(tail) > width {
		tail = ""
	}
	width -= String(tail)
	end := 0
	for cluster, w := range Clusters(s) {
		if width -= w; width < 0 {
			break
		}
		end += len(cluster)
	}
	return s[:end] + tail
}

// TruncateLeft is like Truncate, but keeps the end of the text.
func TruncateLeft(s string, width int, head string) string {
	over := String(s) - width
	if over <= 0 {
		return s
	}
	if String(head) > width {
		head = ""
	}
	over += String(head)
	start := 0
	for cluster, w := range Clusters(s) {
		if over <= 0 {
			break
		}
		over -= w
		start += len(cluster)
	}
	return head + s[start:]
}

// widths caches the widths of 256 code points each.
var widths [(utf8.MaxRune + 1) >> 8]atomic.Pointer[[256]uint8]

// Rune returns the number of columns that a single code point takes. It is much
// faster than String.
func Rune(r rune) int {
	if r < 0 || r > utf8.MaxRune {
		r = utf8.RuneError
	}
	block := widths[r>>8].Load()
	if block == nil {
		block = new([256]uint8)
		for i := range block {
			block[i] = uint8(String(string(r&^0xff | rune(i))))
		}
		widths[r>>8].Store(block)
	}
	return int(block[r&0xff])
}
