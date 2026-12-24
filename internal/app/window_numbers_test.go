package app

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/icex/termdesk/internal/handover"
	"github.com/icex/termdesk/internal/terminal"
	"github.com/icex/termdesk/internal/window"
	"github.com/icex/termdesk/internal/workspace"
	"github.com/icex/termdesk/pkg/geometry"
)

// openWindows opens windows without programs. Their IDs, which are random
// otherwise, have the opposite order of their titles.
func openWindows(m *Model, titles ...string) {
	for _, title := range titles {
		at := geometry.Rect{X: 2 * m.wm.Count(), Y: 1 + m.wm.Count(), Width: 60, Height: 20}
		m.wm.AddWindow(window.NewWindow(string('a'+'z'-rune(title[0]))+title, title, at, nil))
	}
}

func letter(r rune) tea.Key { return tea.Key{Code: r, Text: string(r)} }

// numberKeys are the keys to press before a number, for each place that knows
// number keys.
var numberKeys = map[string][]tea.Key{
	"Normal mode": {{Code: 'a', Mod: tea.ModCtrl}, {Code: tea.KeyEscape}},
	"prefix":      {{Code: 'a', Mod: tea.ModCtrl}},
	"exposé":      {{Code: 'a', Mod: tea.ModCtrl}, {Code: tea.KeyEscape}, {Code: tea.KeyF9}},
}

// pick selects a window by its number and returns the title of the window that
// has the focus then.
func pick(m *Model, place string, number int) string {
	*m = pressKeys(*m, append(slices.Clone(numberKeys[place]), letter(rune('0'+number)))...)
	*m = completeAnimations(*m)
	fw := m.wm.FocusedWindow()
	switch {
	case m.exposeMode:
		return "nothing, exposé is still open"
	case fw == nil:
		return "nothing"
	case fw.Minimized:
		return fw.Title + ", which is minimized"
	}
	return fw.Title
}

func dockTitles(m *Model) []string {
	m.updateDockRunning()
	var titles []string
	for _, item := range m.dock.Items {
		if item.WindowID != "" {
			titles = append(titles, item.FullTitle)
		}
	}
	return titles
}

// checkNumbers checks that the dock lists these windows, and that the numbers
// count them from the left, whichever has been used before.
func checkNumbers(t *testing.T, m *Model, titles ...string) {
	t.Helper()
	if got := dockTitles(m); !slices.Equal(got, titles) {
		t.Errorf("the dock lists %q, want %q", got, titles)
	}
	for place := range numberKeys {
		var got, want []string
		for _, step := range []int{1, 1, 2} {
			for i := 0; i < len(titles); i += step {
				got, want = append(got, pick(m, place, i+1)), append(want, titles[i])
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: the numbers focus %q, want %q", place, got, want)
		}
	}
	if got := dockTitles(m); !slices.Equal(got, titles) {
		t.Errorf("after that the dock lists %q, want %q", got, titles)
	}
}

func TestNumberKeysKeepTheirWindows(t *testing.T) {
	m := setupDesktop(t)
	openWindows(&m, "ant", "bee", "cat", "dog")
	checkNumbers(t, &m, "ant", "bee", "cat", "dog")

	pick(&m, "Normal mode", 2)
	m = completeAnimations(pressKeys(m, letter('w'), letter('y')))
	checkNumbers(t, &m, "ant", "cat", "dog")
	openWindows(&m, "eel")
	checkNumbers(t, &m, "ant", "cat", "dog", "eel")

	for place := range numberKeys {
		pick(&m, "Normal mode", 2)
		if got := pick(&m, place, 5); got != "cat" {
			t.Errorf("%s: a number without a window focuses %s", place, got)
		}
	}
}

func TestNumberKeysAndMinimizedWindows(t *testing.T) {
	for place := range numberKeys {
		for _, tiling := range []bool{false, true} {
			for _, inDock := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, tiling %v, in the dock %v", place, tiling, inDock), func(t *testing.T) {
					m := setupDesktop(t)
					m.animationsOn = true
					m.dock.MinimizeToDock, m.tilingMode = inDock, tiling
					openWindows(&m, "ant", "bee", "cat", "dog")
					bee := m.wm.Windows()[1]
					m.wm.FocusWindow(bee.ID)
					m = completeAnimations(pressKeys(m, letter('m')))
					want := []string{"ant", "bee", "cat", "dog"}
					if !inDock {
						want = []string{"ant", "cat", "dog"}
					}
					if got := dockTitles(&m); !slices.Equal(got, want) {
						t.Errorf("the dock lists %q, want %q", got, want)
					}
					var got, titles []string
					for _, n := range []int{3, 1, 2, 3, 2} {
						got, titles = append(got, pick(&m, place, n)), append(titles, want[n-1])
					}
					if !slices.Equal(got, titles) {
						t.Errorf("the numbers focus %q, want %q", got, titles)
					}
					if bee.Minimized == inDock {
						t.Errorf("in the end the window is minimized: %v", bee.Minimized)
					}
				})
			}
		}
	}
}

// Typing goes on in the window with the number, minimized or not, also from copy mode.
func TestNumberKeysInTerminalMode(t *testing.T) {
	for _, always := range []bool{true, false} {
		for _, fromCopyMode := range []bool{false, true} {
			t.Run(fmt.Sprintf("default mode %v, from copy mode %v", always, fromCopyMode), func(t *testing.T) {
				m := setupDesktop(t)
				m.defaultTerminalMode = always
				names := []string{"ant", "bee", "cat"}
				for _, name := range names {
					openEcho(t, &m, name)
				}
				m.minimizeWindow(m.wm.FocusedWindow())
				m.inputMode = ModeTerminal
				for i, n := range []int{1, 2, 1, 3, 2, 3} {
					if fromCopyMode {
						m = pressKeys(m, tea.Key{Code: 'a', Mod: tea.ModCtrl}, letter('c'))
						if m.inputMode != ModeCopy {
							t.Fatalf("mode %v, want copy mode", m.inputMode)
						}
					}
					if got := pick(&m, "prefix", n); got != names[n-1] || m.inputMode != ModeTerminal {
						t.Errorf("number %d focuses %s in mode %v, want %s in Terminal mode", n, got, m.inputMode, names[n-1])
						continue
					}
					m = pressKeys(m, letter(rune('0'+i)), tea.Key{Code: tea.KeyEnter})
					waitForText(t, m.terminals[m.wm.FocusedWindow().ID], fmt.Sprintf("%s got %d", names[n-1], i))
				}
			})
		}
	}
}

// exposeLabels returns the numbers and titles on the thumbnails of a frame.
func exposeLabels(m Model) []string {
	m.cache.updateGen++
	return regexp.MustCompile(`\d+: [a-z]+`).FindAllString(normalizeViewText(renderViewString(m)), -1)
}

func TestExposeShowsTheNumberKeys(t *testing.T) {
	m := setupDesktop(t)
	m.animationsOn = true
	openWindows(&m, "ant", "bee", "cat", "dog", "eel")
	m.wm.FocusWindow(m.wm.Windows()[1].ID)
	m = completeAnimations(pressKeys(m, letter('m')))

	// after presses a key and checks all frames until the windows are in place. The
	// one in the center has no number.
	after := func(key tea.Key, want ...string) {
		t.Helper()
		var wrong []string
		for m = pressKeys(m, key); m.hasActiveAnimations(); m = update(m, AnimationTickMsg{}) {
			for _, label := range exposeLabels(m) { // others may cover its end
				if !slices.ContainsFunc(want, func(l string) bool { return strings.HasPrefix(l, label) }) && !slices.Contains(wrong, label) {
					wrong = append(wrong, label)
				}
			}
		}
		if wrong != nil {
			t.Errorf("filter %q: windows on their way say %q, want only %q", m.exposeFilter, wrong, want)
		}
		if got := exposeLabels(m); m.exposeMode && !slices.Equal(got, want) {
			t.Errorf("filter %q: the thumbnails say %q, want %q", m.exposeFilter, got, want)
		}
	}
	pick(&m, "Normal mode", 4)
	after(tea.Key{Code: tea.KeyF9}, "1: ant", "3: cat", "5: eel")
	after(tea.Key{Code: tea.KeyTab}, "1: ant", "3: cat", "4: dog")
	after(letter('a'), "2: cat")
	after(letter('t'))
	after(letter('t'), "1: ant", "3: dog", "4: eel") // nothing matches
	after(tea.Key{Code: tea.KeyEscape}, "1: ant", "4: dog", "5: eel")
	after(tea.Key{Code: tea.KeyEscape}, "1: ant", "4: dog", "5: eel")

	m.dock.MinimizeToDock = false
	after(tea.Key{Code: tea.KeyF9}, "1: ant", "3: dog", "4: eel")
	after(letter('a'), "1: ant")
	after(tea.Key{Code: tea.KeyEnter}, "1: ant", "3: dog", "4: eel")
	if m.exposeMode {
		t.Error("exposé is still open")
	}
}

func TestNumberKeysWithManyWindows(t *testing.T) {
	m := setupDesktop(t)
	m.setScreenSize(300, 50)
	titles := []string{"ant", "bee", "cat", "dog", "eel", "fox", "gnu", "hen", "ibis", "jay", "koi"}
	openWindows(&m, titles...)
	for place := range numberKeys {
		for _, n := range []int{9, 1, 5, 9} {
			if got := pick(&m, place, n); got != titles[n-1] {
				t.Errorf("%s: number %d focuses %s, want %s", place, n, got, titles[n-1])
			}
		}
	}
	m = completeAnimations(pressKeys(m, tea.Key{Code: tea.KeyF9}))
	var want []string
	for i, title := range titles {
		if title != "ibis" {
			want = append(want, fmt.Sprintf("%d: %s", i+1, title))
		}
	}
	if got := exposeLabels(m); !slices.Equal(got, want) {
		t.Errorf("the thumbnails say %q, want %q", got, want)
	}
}

func TestWindowOrderAfterWorkspaceSwitch(t *testing.T) {
	d := newLiveDesk(t)
	first, second := d.inWorkspace(), t.TempDir()
	openWindows(&d.m, "ant", "bee", "cat")
	d.m.wm.FocusWindow(d.m.wm.Windows()[0].ID)
	d.switchTo(second)
	openWindows(&d.m, "dog", "eel")
	d.m.wm.FocusWindow(d.m.wm.Windows()[0].ID)
	d.switchTo(first)
	checkNumbers(t, &d.m, "ant", "bee", "cat")
	d.switchTo(second)
	checkNumbers(t, &d.m, "dog", "eel")
}

func TestWindowOrderInWorkspaceFile(t *testing.T) {
	m := setupDesktop(t)
	openWindows(&m, "ant", "bee", "cat", "dog")
	for _, title := range []string{"cat", "ant"} { // the last ones in the file
		m.wm.FocusWindow(string('a'+'z'-rune(title[0])) + title)
	}
	dir := t.TempDir()
	path := workspace.GetWorkspacePath(dir)
	if err := workspace.SaveWorkspace(m.captureWorkspaceState(), dir); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	order := regexp.MustCompile(`(?m)^order = .*\n`)
	for _, tt := range []struct {
		name, file string
		want       []string // nil: any order that does not change
	}{
		{"as saved", string(saved), []string{"ant", "bee", "cat", "dog"}},
		{"by an older version", order.ReplaceAllString(string(saved), ""), []string{"bee", "dog", "cat", "ant"}},
		{"with negative numbers", order.ReplaceAllString(string(saved), "order = -9\n"), []string{"bee", "dog", "cat", "ant"}},
		{"with one number for all", order.ReplaceAllString(string(saved), "order = 2\n"), nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(tt.file), 0o600); err != nil {
				t.Fatal(err)
			}
			state, err := workspace.LoadWorkspace(dir)
			if err != nil {
				t.Fatal(err)
			}
			state.Trusted = true
			m := setupDesktop(t)
			defer m.closeAllTerminals()
			openWindows(&m, "yak", "zebu") // while the file waited for approval
			m.restoreWorkspace(state, "")
			want := append([]string{"yak", "zebu"}, tt.want...)
			if tt.want == nil {
				want = dockTitles(&m)
			}
			checkNumbers(t, &m, want...)
			openWindows(&m, "eel")
			checkNumbers(t, &m, append(want, "eel")...)
		})
	}
}

func TestWindowOrderAfterRestart(t *testing.T) {
	for _, tt := range []struct {
		name       string
		change     func(*handover.App)
		background []string
	}{
		{"from this version", nil, []string{"dog", "eel", "fox"}},
		{"from an older version", func(s *handover.App) {
			for _, ws := range append(s.Background, s.Active) {
				for i := range ws.Windows {
					ws.Windows[i].Order = 0
				}
			}
		}, []string{"eel", "fox", "dog"}}, // from the lowest to the highest
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := setupDesktop(t)
			const other = "/other/.termdesk-workspace.toml"
			openWindows(&m, "dog", "eel", "fox")
			m.wm.FocusWindow(m.wm.Windows()[0].ID)
			m.backgroundWorkspaces[other] = m.activeWorkspace()
			m.wm, m.terminals = window.NewManager(m.width, m.height), make(map[string]*terminal.Terminal)
			m.updateDockReserved()
			openEcho(t, &m, "ant")
			bee := openEcho(t, &m, "bee")
			openEcho(t, &m, "cat")
			m.wm.FocusWindow(bee.ID)
			m.updateDockRunning()

			next := restarted(t, &m, tt.change)
			checkNumbers(t, &next, "ant", "bee", "cat")
			openWindows(&next, "gnu")
			checkNumbers(t, &next, "ant", "bee", "cat", "gnu")
			bg := next.backgroundWorkspaces[other]
			next.wm, next.terminals = bg.wm, bg.terminals
			checkNumbers(t, &next, tt.background...)
		})
	}
}
