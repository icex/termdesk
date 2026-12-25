package app

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/icex/termdesk/internal/config"
)

func helpText(m Model) string {
	var text []string
	for _, tab := range m.helpOverlay().Tabs {
		text = append(text, tab.Lines...)
	}
	return strings.Join(text, "\n")
}

// The prefix has keys of its own, which come before the configured ones.
func TestHelpOfPrefixKeys(t *testing.T) {
	m := setupDesktop(t)
	check := func(want map[string]string) {
		t.Helper()
		found := make(map[string]string)
		for _, line := range regexp.MustCompile(`(?m)^  \+ (\S+(?: / \S+)?) +(.*)$`).FindAllStringSubmatch(helpText(m), -1) {
			for _, key := range regexp.MustCompile(` / |/`).Split(line[1], -1) {
				if found[key] != "" && key != "none" {
					t.Errorf("%s + %s is said to be %q and %q", m.keybindings.Prefix, key, found[key], line[2])
				}
				found[key] = line[2]
			}
		}
		for key, text := range want {
			if found[key] != text {
				t.Errorf("%s + %s is said to be %q, want %q", m.keybindings.Prefix, key, found[key], text)
			}
		}
	}
	check(map[string]string{
		"x": "Close Pane (split) / Close Window", "o": "Next Pane", "y": "Clipboard history",
		"h": "Snap Left / Right", "l": "Snap Left / Right", "t": "Tile All",
	})
	kb := config.DefaultKeyBindings()
	kb.Expose, kb.Center, kb.ClipboardHistory = "X", "O", "H" // free
	kb.SnapLeft, kb.TileAll = "c", "%"                        // taken
	m.keybindings, m.actionMap = kb, BuildActionMap(kb)
	check(map[string]string{
		"X": "Exposé", "O": "Center", "H": "Clipboard",
		"c": "Copy mode", "l": "Snap Left / Right", "%": "Split Horizontal", "t": "",
	})
	kb.Cascade = "-"
	m.keybindings, m.actionMap = kb, BuildActionMap(kb)
	check(map[string]string{"-": "Cascade", "l": "Snap Left / Right"})
}

func TestHelpOfQuit(t *testing.T) {
	for key, want := range map[string][]string{
		"q":      {"q             Quit (from Normal mode)", "Prefix + q    Quit (from Terminal)"},
		"ctrl+q": {"ctrl+q        Quit (from Normal mode)", "Prefix + ctrl+q Quit (from Terminal)"},
		"x":      {"x             Quit (from Normal mode)"}, // Prefix + x closes the window
	} {
		m := setupDesktop(t)
		m.keybindings.Quit = key
		var lines []string
		for _, line := range strings.Split(helpText(m), "\n") {
			if strings.Contains(line, "Quit (from") {
				lines = append(lines, strings.TrimSpace(line))
			}
		}
		if !slices.Equal(lines, want) {
			t.Errorf("quit = %q: the help says %q, want %q", key, lines, want)
		}
	}
}

func TestPrefixKeysComeBeforeActions(t *testing.T) {
	keys := map[string]tea.Key{"esc": {Code: tea.KeyEscape}, "tab": {Code: tea.KeyTab}, "shift+tab": {Code: tea.KeyTab, Mod: tea.ModShift}}
	for char := '!'; char <= '~'; char++ {
		keys[string(char)] = letter(char)
	}
	for name, key := range keys {
		m := setupDesktop(t)
		m.actionMap = map[string]string{name: "quit"}
		m = prefixed(m, key)
		if runs, want := m.confirmClose != nil, !slices.Contains(prefixKeys, name); runs != want {
			t.Errorf("%s after the prefix runs the action it is configured for: %v, want %v", name, runs, want)
		}
	}
}

func TestHelpSeparatesKeys(t *testing.T) {
	m := setupDesktop(t)
	for _, want := range []string{"alt+left/alt+right", "alt+up/alt+down"} {
		if text := helpText(m); !strings.Contains(text, want) {
			t.Errorf("no %q in the help:\n%s", want, regexp.MustCompile(`(?m)^.*Resize.*$`).FindAllString(text, -1))
		}
	}
}

// The strip of thumbnails is horizontal.
func TestArrowsInExpose(t *testing.T) {
	for _, tt := range []struct {
		key  tea.Key
		want string
	}{
		{tea.Key{Code: tea.KeyRight}, "cat"},
		{tea.Key{Code: tea.KeyDown}, "cat"},
		{tea.Key{Code: tea.KeyTab}, "cat"},
		{tea.Key{Code: tea.KeyLeft}, "ant"},
		{tea.Key{Code: tea.KeyUp}, "ant"},
		{tea.Key{Code: tea.KeyTab, Mod: tea.ModShift}, "ant"},
	} {
		m := setupDesktop(t)
		openWindows(&m, "ant", "bee", "cat")
		pick(&m, "exposé", 2)
		m = pressKeys(m, tea.Key{Code: tea.KeyF9}, tt.key)
		if got := focusedTitle(m); got != tt.want || !m.exposeMode {
			t.Errorf("%v: %s is in the center, want %s", tt.key, got, tt.want)
		}
	}
}
