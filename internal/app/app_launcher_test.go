package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/icex/termdesk/internal/launcher"
)

// openLauncher returns a model showing the launcher, with only the given
// programs in PATH.
func openLauncher(t *testing.T, programs ...string) Model {
	t.Helper()
	bin := t.TempDir()
	for _, name := range programs {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)

	m := setupReadyModel()
	t.Cleanup(m.closeAllTerminals)
	m.launcher.RecentApps = nil
	m = press(m, tea.Key{Code: tea.KeySpace, Mod: tea.ModCtrl})
	ret, _ := m.Update(launcher.ScanExecIndex()())
	return ret.(Model)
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
