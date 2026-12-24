package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/icex/termdesk/internal/widget"

	tea "charm.land/bubbletea/v2"
)

func modelWithWidgets(enabled []string, custom ...*widget.ShellWidget) Model {
	m := setupReadyModel()
	m.customWidgets = make(map[string]*widget.ShellWidget)
	for _, cw := range custom {
		m.widgetRegistry.Register(widget.WidgetMeta{Name: cw.WidgetName})
		m.customWidgets[cw.WidgetName] = cw
	}
	m.widgetBar = widget.NewBar(m.widgetRegistry, enabled, "", "", m.customWidgets)
	return m
}

// fakeCommands puts shell scripts under the given names first in PATH.
func fakeCommands(t *testing.T, scripts map[string]string) {
	t.Helper()
	dir := t.TempDir()
	for name, script := range scripts {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
}

// startWidgets delivers the periodic stats message and runs the resulting
// commands like Bubble Tea does, each part of a batch on its own.
func startWidgets(m Model, results chan<- tea.Msg) Model {
	updated, cmd := m.Update(SystemStatsMsg{})
	var run func(tea.Cmd)
	run = func(cmd tea.Cmd) {
		msg := cmd()
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, cmd := range batch {
				go run(cmd)
			}
			return
		}
		results <- msg
	}
	go run(cmd)
	return updated.(Model)
}

// nextWidgetResult waits less than the timeout of a custom widget.
func nextWidgetResult(t *testing.T, results <-chan tea.Msg) tea.Msg {
	t.Helper()
	timeout := time.After(1800 * time.Millisecond)
	for {
		select {
		case msg := <-results:
			switch msg.(type) {
			case CustomWidgetResultMsg, BuiltinWidgetDataMsg:
				return msg
			}
		case <-timeout:
			t.Fatal("no widget result")
		}
	}
}

func TestSlowWidgetsDoNotDelayOthers(t *testing.T) {
	release := filepath.Join(t.TempDir(), "release")
	// The commands also stop when the test process is gone: a failing test
	// releases nothing.
	wait := "until [ -e '" + release + "' ] || ! kill -0 $PPID; do sleep 0.02; done; "
	fakeCommands(t, map[string]string{
		"df":     "echo Filesystem Size Used Avail Use% Mounted on; echo root 1G 1G 1G 42% /",
		"docker": wait + "echo c0ffee",
	})
	m := modelWithWidgets([]string{"slow", "fast", "docker", "disk"},
		&widget.ShellWidget{WidgetName: "slow", Command: wait + "echo late"},
		&widget.ShellWidget{WidgetName: "fast", Command: "echo ok"})
	docker := (&widget.DockerWidget{Available: true, Count: 1}).Render()

	results := make(chan tea.Msg, 16)
	m = startWidgets(m, results)
	for range 2 {
		updated, _ := m.Update(nextWidgetResult(t, results))
		m = updated.(Model)
	}
	bar := m.widgetBar.Render()
	if !strings.Contains(bar, "ok") || !strings.Contains(bar, "42%") {
		t.Fatalf("bar=%q while two commands are running, want the other two results", bar)
	}

	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		updated, _ := m.Update(nextWidgetResult(t, results))
		m = updated.(Model)
	}
	bar = m.widgetBar.Render()
	if !strings.Contains(bar, "late") || !strings.Contains(bar, docker) {
		t.Fatalf("bar=%q, want the slow results too", bar)
	}
}

func TestCustomWidgetRunsOnceAtATime(t *testing.T) {
	log := filepath.Join(t.TempDir(), "runs")
	runs := func() int {
		data, _ := os.ReadFile(log)
		return strings.Count(string(data), "\n")
	}
	m := modelWithWidgets([]string{"failing"},
		&widget.ShellWidget{WidgetName: "failing", Command: "echo run >>'" + log + "'; false", Interval: 1})

	results := make(chan tea.Msg, 16)
	m = startWidgets(m, results)
	result := nextWidgetResult(t, results)

	// The interval is over, but the model does not know the result yet.
	time.Sleep(1100 * time.Millisecond)
	m = startWidgets(m, results)
	time.Sleep(300 * time.Millisecond)
	if got := runs(); got != 1 {
		t.Fatalf("command ran %d times, want 1 until its result is delivered", got)
	}

	updated, _ := m.Update(result)
	startWidgets(updated.(Model), results)
	nextWidgetResult(t, results)
	if got := runs(); got != 2 {
		t.Fatalf("command ran %d times, want 2 after the failed run was delivered", got)
	}
}

func TestFailedDiskReadKeepsLastValue(t *testing.T) {
	fakeCommands(t, map[string]string{"df": "exit 1"})
	m := setupReadyModel()
	m.widgetBar = &widget.Bar{Widgets: []widget.Widget{&widget.DiskWidget{UsedPct: 42}}}

	results := make(chan tea.Msg, 16)
	m = startWidgets(m, results)
	updated, _ := m.Update(nextWidgetResult(t, results))
	if bar := updated.(Model).widgetBar.Render(); !strings.Contains(bar, "42%") {
		t.Fatalf("bar=%q, want the last value", bar)
	}
}
