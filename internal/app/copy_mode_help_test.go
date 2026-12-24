package app

import (
	"cmp"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/icex/termdesk/internal/terminal"
	"github.com/icex/termdesk/internal/window"
	"github.com/icex/termdesk/pkg/geometry"
)

// namedKeys are the keys that the help does not show as what they type.
var namedKeys = map[string]tea.Key{
	"Up": {Code: tea.KeyUp}, "Down": {Code: tea.KeyDown}, "Left": {Code: tea.KeyLeft}, "Right": {Code: tea.KeyRight},
	"PgUp": {Code: tea.KeyPgUp}, "PgDown": {Code: tea.KeyPgDown}, "PgDn": {Code: tea.KeyPgDown},
	"Home": {Code: tea.KeyHome}, "End": {Code: tea.KeyEnd}, "Enter": {Code: tea.KeyEnter}, "Esc": {Code: tea.KeyEscape},
	"Ctrl+U": {Code: 'u', Mod: tea.ModCtrl}, "Ctrl+D": {Code: 'd', Mod: tea.ModCtrl},
}

// effectInCopyMode uses a key, or the mouse, in the middle of a text, with the cursor
// on a bracket that has been searched, and says in words what has happened.
func effectInCopyMode(t *testing.T, key string, selecting bool) string {
	t.Helper()
	const line = "    one two ( three ) four"
	text := slices.Repeat([]string{"text"}, 100)
	text[30], text[50], text[70] = line, line, line
	text[43], text[55] = "", ""

	m := setupDesktop(t)
	w := window.NewWindow("w", "w", geometry.Rect{X: 10, Y: 2, Width: 60, Height: 18}, nil)
	m.wm.AddWindow(w)
	area := w.ContentRect() // 16 lines
	term, err := terminal.New("/bin/cat", nil, area.Width, area.Height, 0, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	run(t, term)
	term.RestoreBuffer(strings.Join(text, "\n"))
	m.terminals["w"], m.inputMode = term, ModeTerminal
	m.clipboard.Copy("old")
	m = typeText(prefixed(m, letter('c')), "/(")
	m = typeText(press(m, namedKeys["Enter"]), "n")
	if selecting {
		m = typeText(m, "v")
	}
	x, y, start := m.copyCursorX, m.copyCursorY, m.selStart

	if named, ok := namedKeys[key]; ok {
		m = press(m, named)
	} else if key == "Mouse drag" {
		from := tea.Mouse{X: area.X + 1, Y: area.Y + 1, Button: tea.MouseLeft}
		to := tea.Mouse{X: area.X + 3, Y: area.Y + 2, Button: tea.MouseLeft}
		m = send(m, tea.MouseClickMsg(from), tea.MouseMotionMsg(to), tea.MouseReleaseMsg(to))
	} else {
		m = typeText(m, key)
	}

	clip := m.clipboard.Paste()
	copied := map[string]string{"old": "", "(": "copy ", line: "copy line ", "old(": "append clipboard "}[clip]
	switch {
	case m.inputMode == ModeNormal:
		return copied + "normal"
	case m.inputMode == ModeTerminal:
		typeText(m, "typed")
		waitForText(t, term, "typed")
		if strings.Contains(term.CaptureFullBuffer(1000), clip+"typed") {
			copied += "paste "
		}
		return copied + "terminal"
	case m.copySearchActive && m.copySearchDir > 0:
		return copied + "search forward"
	case m.copySearchActive:
		return copied + "search backward"
	case selecting && !m.selActive:
		return copied + "clear"
	case m.selActive != selecting || m.selStart != start:
		return copied + "select"
	case m.copyCursorY != y:
		return copied + cmp.Or(map[int]string{
			-1: "up one line", -3: "up 3 lines", -8: "up half a page", -16: "up one page", -50: "oldest line",
			1: "down one line", 2: "down 2 lines", 8: "down half a page", 16: "down one page", 49: "newest line",
			-20: "previous match", 20: "next match", -7: "paragraph", 6: "paragraph",
		}[m.copyCursorY-y], fmt.Sprintf("moves by %d lines", m.copyCursorY-y))
	case m.copyCursorX != x:
		return copied + cmp.Or(map[int]string{
			4: "line start indent", 8: "word", 11: "left", 13: "right", 14: "word", 18: "word", 20: "matching bracket", 25: "line end",
		}[m.copyCursorX], fmt.Sprintf("moves to column %d", m.copyCursorX))
	}
	return strings.TrimSpace(copied)
}

// The help and the README name what the keys of copy mode do, and nothing else.
func TestCopyModeHelp(t *testing.T) {
	m := setupDesktop(t)
	tabs := m.helpOverlay().Tabs
	help := tabs[slices.IndexFunc(tabs, func(tab HelpTab) bool { return strings.HasSuffix(tab.Title, "Copy") })]
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, table, _ := strings.Cut(string(readme), "\n### Copy mode")
	table, _, _ = strings.Cut(table, "\n## ")

	type line struct {
		keys []string
		text string
	}
	var lines []line
	does := make(map[string][]string) // the words for the effects of a key
	for text, format := range map[string]string{
		strings.Join(help.Lines, "\n"): `(?m)^  (.*[^ :\n])  +(.*)$`, // with a colon: ways into copy mode
		table:                          "(?m)^\\| `(.*)` \\| (.*) \\|$",
	} {
		found := regexp.MustCompile(format).FindAllStringSubmatch(text, -1)
		if found == nil {
			t.Errorf("no keys in %q", text)
		}
		for _, part := range found {
			keys := regexp.MustCompile("`?(?: / |, )`?").Split(part[1], -1)
			lines = append(lines, line{keys, part[2]})
			for _, key := range keys {
				t.Run(key, func(t *testing.T) {
					words := strings.Fields(effectInCopyMode(t, key, false) + " " + effectInCopyMode(t, key, true))
					slices.Sort(words)
					does[key] = slices.Compact(words)
				})
			}
		}
	}

	effects := regexp.MustCompile(`\b(up|down|left|right|lines?|page|half|oldest|newest|start|indent|end|word|paragraph|bracket|` +
		`search|forward|backward|next|previous|match|select|clear|copy|append|clipboard|paste|normal|terminal)\b`)
	for _, l := range lines {
		says := strings.NewReplacer("yank", "copy", "toggle", "clear").Replace(strings.ToLower(l.text))
		var done []string
		for _, key := range l.keys {
			if len(does[key]) == 0 {
				t.Errorf("%s does nothing, but the text is %q", key, l.text)
			}
			for _, word := range does[key] {
				if !strings.Contains(says, word) {
					t.Errorf("%s does %q, but the text is %q", key, does[key], l.text)
					break
				}
			}
			done = append(done, does[key]...)
		}
		for _, word := range effects.FindAllString(says, -1) {
			if !slices.Contains(done, word) {
				t.Errorf("%q do %q, but the text is %q", l.keys, done, l.text)
				break
			}
		}
	}
}
