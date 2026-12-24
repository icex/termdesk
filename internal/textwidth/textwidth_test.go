package textwidth

import (
	"testing"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
)

func TestString(t *testing.T) {
	for s, want := range map[string]int{
		"":               0,
		"abc":            3,
		"e\u0301":        1,
		"你好":             4,
		"हिन्दी":         2,
		"น้ำ":            1,
		"👩‍💻👍🏽🇷🇴":        6,
		"☀":              1,
		"☀\ufe0f":        2,
		"1️⃣ #️⃣":        5,
		"│ ─ 5° …":       8,
		"\uf120":         1,
		"a\x1b[1mb\tc\n": 6, // only the control characters take no room
	} {
		if got := String(s); got != want {
			t.Errorf("%q: %d columns, want %d", s, got, want)
		}
		if got := lipgloss.Width(s); got != want && s != "a\x1b[1mb\tc\n" {
			t.Errorf("%q: Lip Gloss counts %d columns, want %d", s, got, want)
		}
	}
}

func TestTruncate(t *testing.T) {
	for _, tt := range []struct {
		s           string
		width       int
		left, right string
	}{
		{"abcdef", 6, "abcdef", "abcdef"},
		{"abcdef", 4, "abc…", "…def"},
		{"abcdef", 1, "…", "…"},
		{"abcdef", 0, "", ""},
		{"abcdef", -3, "", ""},
		{"你好世界", 8, "你好世界", "你好世界"},
		{"你好世界", 6, "你好…", "…世界"}, // half a character does not fit
		{"1️⃣2️⃣3️⃣", 5, "1️⃣2️⃣…", "…2️⃣3️⃣"},
		{"हिन्दी में काम", 4, "हिन्दी …", "… काम"},
	} {
		if got := Truncate(tt.s, tt.width, "…"); got != tt.left {
			t.Errorf("%q in %d columns: got %q, want %q", tt.s, tt.width, got, tt.left)
		}
		if got := TruncateLeft(tt.s, tt.width, "…"); got != tt.right {
			t.Errorf("end of %q in %d columns: got %q, want %q", tt.s, tt.width, got, tt.right)
		}
	}
}

func TestRuneIsStringOfOneRune(t *testing.T) {
	for r := rune(0); r <= utf8.MaxRune; r++ {
		if got, want := Rune(r), String(string(r)); got != want {
			t.Fatalf("%U: %d columns, want %d", r, got, want)
		}
	}
	if Rune(-1) != 1 || Rune(utf8.MaxRune+1) != 1 {
		t.Error("invalid characters are shown as U+FFFD")
	}
}

func BenchmarkRune(b *testing.B) {
	n := 0
	for b.Loop() {
		n += Rune('a') + Rune('─') + Rune('你')
	}
	_ = n
}
