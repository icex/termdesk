package app

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/icex/termdesk/internal/launcher"
)

// openLauncher returns a model showing the launcher, with only the given
// programs in PATH.
func openLauncher(t *testing.T, programs ...string) Model {
	t.Helper()
	t.Setenv("PATH", t.TempDir())
	installPrograms(t, programs...)

	m := setupReadyModel()
	t.Cleanup(m.closeAllTerminals)
	m.launcher.RecentApps = nil
	clear(m.launcher.Favorites)
	m = press(m, tea.Key{Code: tea.KeySpace, Mod: tea.ModCtrl})
	ret, _ := m.Update(launcher.ScanExecIndex()())
	return ret.(Model)
}

func installPrograms(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(os.Getenv("PATH"), name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func press(m Model, key tea.Key) Model {
	ret, _ := m.Update(tea.KeyPressMsg(key))
	return ret.(Model)
}

func typeText(m Model, text string) Model {
	for _, ch := range text {
		m = press(m, tea.Key{Code: ch, Text: string(ch)})
	}
	return m
}

func TestLauncherEnterRunsTypedText(t *testing.T) {
	tests := []struct {
		typed string
		tab   bool   // complete with Tab before Enter
		want  string // program and arguments of the window that opens
	}{
		{typed: "top", want: "top"},
		{typed: "ls -la", want: "ls -la"},
		{typed: "sys", tab: true, want: "htop"}, // completes to "System Monitor"
		{typed: "system mon", want: "htop"},
	}
	for _, tt := range tests {
		t.Run(tt.typed, func(t *testing.T) {
			m := openLauncher(t, "htop", "ls", "lscp", "systemctl", "top")
			m.launcher.RecentApps = []string{"htop"}
			m = typeText(m, tt.typed)
			if tt.tab {
				m = press(m, tea.Key{Code: tea.KeyTab})
			}
			query := m.launcher.Query
			m = press(m, tea.Key{Code: tea.KeyEnter})

			wins := m.wm.Windows()
			if len(wins) != 1 {
				t.Fatalf("%q + Enter opened %d windows, want 1", query, len(wins))
			}
			got := strings.Join(append([]string{filepath.Base(wins[0].Command)}, wins[0].Args...), " ")
			if got != tt.want {
				t.Errorf("%q + Enter runs %q, want %q", query, got, tt.want)
			}
		})
	}
}

func TestLauncherFindsProgramsInstalledLater(t *testing.T) {
	m := openLauncher(t, "cargo")
	m = press(m, tea.Key{Code: tea.KeyEscape})
	installPrograms(t, "rg")

	ret, scan := m.Update(tea.KeyPressMsg{Code: tea.KeySpace, Mod: tea.ModCtrl})
	if scan == nil {
		t.Fatal("opening the launcher again does not look for new programs")
	}
	ret, _ = ret.Update(scan())
	m = typeText(ret.(Model), "rg")
	if got := m.launcher.SelectedEntry(); got == nil || got.Command != "rg" {
		t.Errorf("typing %q selects %+v", "rg", got)
	}
}

// scrolledLauncher returns a model whose launcher lists app00 to app19 with
// app12 selected, which is past the rows that fit.
func scrolledLauncher(t *testing.T) Model {
	t.Helper()
	var apps []string
	for i := range 20 {
		apps = append(apps, fmt.Sprintf("app%02d", i))
	}
	m := typeText(openLauncher(t, apps...), "app")
	for range 12 {
		m = press(m, tea.Key{Code: tea.KeyDown})
	}
	return m
}

var launcherRow = regexp.MustCompile(`│  (▸| ) .*(app\d\d)`)

// shownApps returns the app on each screen row of the launcher's list, and the
// highlighted one.
func shownApps(m Model) (rows map[int]string, highlighted string) {
	rows = make(map[int]string)
	for y, line := range strings.Split(normalizeViewText(renderViewString(m)), "\n") {
		if match := launcherRow.FindStringSubmatch(line); match != nil {
			rows[y] = match[2]
			if match[1] == "▸" {
				highlighted = match[2]
			}
		}
	}
	return rows, highlighted
}

func TestLauncherListFollowsSelection(t *testing.T) {
	m := scrolledLauncher(t)
	for height := 40; height > 8; height -= 5 { // the list starts on row 8
		m = resizeTo(m, 120, height)
		for _, key := range []rune{tea.KeyDown, tea.KeyUp} {
			for range 21 { // around both ends
				rows, highlighted := shownApps(m)
				if want := m.launcher.SelectedEntry().Name; highlighted != want || len(rows) != min(8, height-8) {
					t.Fatalf("height %d: %s is selected, but %q is highlighted in %v", height, want, highlighted, rows)
				}
				m = press(m, tea.Key{Code: key})
			}
		}
	}

	m = typeText(scrolledLauncher(t), "1")
	if rows, highlighted := shownApps(m); highlighted != "app10" || len(rows) != 8 {
		t.Errorf("typing on a scrolled list highlights %q in %v, want app10", highlighted, rows)
	}
}

func TestLauncherMouseActsOnShownRow(t *testing.T) {
	m := scrolledLauncher(t)
	rows, highlighted := shownApps(m)
	if highlighted != "app12" {
		t.Fatalf("highlighted %q in %v, want app12", highlighted, rows)
	}
	for y, app := range rows {
		ret, _ := m.Update(tea.MouseMotionMsg(tea.Mouse{X: m.width / 2, Y: y}))
		m = ret.(Model)
		if after, highlighted := shownApps(m); highlighted != app || !maps.Equal(after, rows) {
			t.Errorf("hovering %s highlights %q in %v", app, highlighted, after)
		}

		clicked := scrolledLauncher(t)
		ret, _ = clicked.Update(tea.MouseClickMsg(tea.Mouse{X: m.width / 2, Y: y, Button: tea.MouseLeft}))
		wins := ret.(Model).wm.Windows()
		if len(wins) != 1 || filepath.Base(wins[0].Command) != app {
			t.Errorf("clicking %s opened %v", app, wins)
		}
	}
}

func TestLauncherPinsHighlightedApp(t *testing.T) {
	pin := tea.Key{Code: 'p', Mod: tea.ModCtrl}
	m := press(scrolledLauncher(t), pin)
	if _, highlighted := shownApps(m); highlighted != "app12" || !m.launcher.IsFavorite("app12") {
		t.Errorf("pinning app12 highlights %q, favorites %v", highlighted, m.launcher.Favorites)
	}
	if toast := m.notifications.HistoryItems()[0]; toast.Body != "app12" {
		t.Errorf("pinning app12 reports %q", toast.Title+": "+toast.Body)
	}
	if m = press(m, pin); len(m.launcher.Favorites) != 0 {
		t.Errorf("pinning twice leaves favorites %v", m.launcher.Favorites)
	}
}

func TestLauncherKeepsSelectionWhenProgramsChange(t *testing.T) {
	m := scrolledLauncher(t)
	for range 7 {
		m = press(m, tea.Key{Code: tea.KeyDown})
	}
	apps := m.launcher.ExecIndex
	for _, tt := range []struct {
		programs []string
		want     string
	}{
		{slices.Concat([]string{"app"}, apps), "app19"},
		{apps[4:], "app19"},
		{apps[:12], "app00"}, // app19 is gone
	} {
		ret, _ := m.Update(launcher.ExecIndexReadyMsg(tt.programs))
		m = ret.(Model)
		if rows, highlighted := shownApps(m); highlighted != tt.want || len(rows) != 8 {
			t.Errorf("with programs %v, %q is highlighted in %v, want %s", tt.programs, highlighted, rows, tt.want)
		}
	}
}

func TestLauncherRowsMatchMouseAtAnySize(t *testing.T) {
	m := scrolledLauncher(t)
	for _, width := range []int{20, 45, 57, 58, 120} {
		for height := 20; height <= 50; height++ {
			m = resizeTo(m, width, height)
			rows, _ := shownApps(m)
			if len(rows) != 8 {
				t.Fatalf("%dx%d shows %v", width, height, rows)
			}
			for y, app := range rows {
				ret, _ := m.Update(tea.MouseMotionMsg(tea.Mouse{X: width / 2, Y: y}))
				m = ret.(Model)
				if got := m.launcher.SelectedEntry().Name; got != app {
					t.Fatalf("%dx%d: hovering %s selects %s", width, height, app, got)
				}
			}
		}
	}
}
