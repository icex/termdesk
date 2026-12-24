package app

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/icex/termdesk/internal/terminal"
)

// setupPerfLog turns on the log, with a line for each frame, in a home where an
// earlier desktop has left one.
func setupPerfLog(t *testing.T) (path string) {
	t.Helper()
	home, interval := t.TempDir(), perfLogInterval
	t.Setenv("HOME", home)
	t.Setenv("TERMDESK_PERF", "1")
	t.Cleanup(func() { perfLogInterval = interval })
	perfLogInterval = 0
	path = filepath.Join(home, ".local", "share", "termdesk", "perf.log")
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte("an earlier desktop\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	return path
}

// runWithPerfLog runs a model as the program does, until it has drawn a frame.
func runWithPerfLog(t *testing.T, m Model) {
	t.Helper()
	p := tea.NewProgram(m, tea.WithInput(nil), tea.WithOutput(io.Discard),
		tea.WithWindowSize(m.width, m.height), tea.WithoutSignals())
	go p.Send(tea.Quit())
	if _, err := p.Run(); err != nil {
		t.Error(err)
	}
}

// checkPerfLog checks that the log is that of so many desktops, one after the other:
// a header and lines of each.
func checkPerfLog(t *testing.T, path string, desktops int) {
	t.Helper()
	log, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const part = `=== termdesk perf log \S+ ===\ntime .*\n(\d\d:\d\d:\d\d\.\d{3} .*\(avg: .*\)\n)+`
	if !regexp.MustCompile(fmt.Sprintf(`^(%s){%d}$`, part, desktops)).Match(log) {
		t.Errorf("this is not the log of %d desktops:\n%q", desktops, log)
	}
}

func TestNewDesktopBeginsNewPerfLog(t *testing.T) {
	path := setupPerfLog(t)
	first := setupDesktop(t)
	runWithPerfLog(t, first)
	for range 20 { // more than the next one will draw
		screen(first)
	}
	checkPerfLog(t, path, 1)

	// Another session starts, and the first one goes on.
	runWithPerfLog(t, setupDesktop(t))
	screen(first)
	checkPerfLog(t, path, 1)
}

// The build that checks whether it can go on leaves the log alone, however long
// that takes. Once it goes on, so does the log.
func TestPerfLogOverRestart(t *testing.T) {
	path := setupPerfLog(t)
	m := setupDesktop(t)
	runWithPerfLog(t, m)
	openEcho(t, &m, "program")
	s, _, err := m.pauseForRestart()
	if err != nil {
		t.Fatal(err)
	}
	s = handOver(t, s)

	content := func() (string, time.Time) {
		t.Helper()
		log, err := os.ReadFile(path)
		info, statErr := os.Stat(path)
		if err := errors.Join(err, statErr); err != nil {
			t.Fatal(err)
		}
		return string(log), info.ModTime()
	}
	hourAgo := time.Now().Add(-time.Hour) // the clock of a file system can be coarse
	if err := os.Chtimes(path, hourAgo, hourAgo); err != nil {
		t.Fatal(err)
	}
	before, changed := content()
	if err := CheckHandover(s); err != nil {
		t.Error(err)
	}
	if got, at := content(); got != before || !at.Equal(changed) {
		t.Errorf("the check leaves a log of %v:\n%s\nbefore, of %v:\n%s", at, got, changed, before)
	}

	next := NewResumed(s, terminal.Adopt)
	defer next.closeAllTerminals()
	runWithPerfLog(t, next)
	checkPerfLog(t, path, 2)
}
