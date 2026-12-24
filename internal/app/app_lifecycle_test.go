package app

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/icex/termdesk/internal/terminal"
	"github.com/icex/termdesk/internal/window"
	"github.com/icex/termdesk/internal/workspace"
)

// msgCollector takes the place of the running program: what the PTY goroutines
// send ends up in a channel, and the test decides when the model gets it.
type msgCollector struct{ ch chan tea.Msg }

func (c msgCollector) Init() tea.Cmd { return nil }
func (c msgCollector) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	c.ch <- msg
	return c, nil
}
func (c msgCollector) View() tea.View { return tea.NewView("") }

// liveDesk is a desktop with real shells whose messages reach the model.
type liveDesk struct {
	t       *testing.T
	m       Model
	ch      chan tea.Msg
	answers int
}

func newLiveDesk(t *testing.T) *liveDesk {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TERMDESK_HOME", home)
	t.Setenv("TERMDESK_CONFIG_PATH", filepath.Join(home, "config.toml"))
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("ENV", "")

	d := &liveDesk{t: t, m: setupReadyModel(), ch: make(chan tea.Msg, 10000)}
	d.m.projectConfig = nil
	d.m.defaultTerminalMode = true
	p := tea.NewProgram(msgCollector{d.ch}, tea.WithInput(nil), tea.WithOutput(io.Discard), tea.WithoutRenderer(), tea.WithoutSignalHandler())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = p.Run()
	}()
	d.m.progRef.p = p
	t.Cleanup(func() {
		d.m.closeAllTerminals()
		p.Kill()
		<-done
	})
	return d
}

func (d *liveDesk) update(msg tea.Msg) {
	ret, _ := d.m.Update(msg)
	d.m = ret.(Model)
}

func (d *liveDesk) press(keys ...tea.Key) {
	for _, k := range keys {
		d.update(tea.KeyPressMsg(k))
	}
}

// prefix presses the prefix key followed by k.
func (d *liveDesk) prefix(k tea.Key) {
	d.press(tea.Key{Code: 'a', Mod: tea.ModCtrl}, k)
}

// waitFor delivers messages until cond holds.
func (d *liveDesk) waitFor(what string, cond func() bool) {
	d.t.Helper()
	deadline := time.After(20 * time.Second)
	for !cond() {
		select {
		case msg := <-d.ch:
			d.deliver(msg)
		case <-time.After(10 * time.Millisecond):
		case <-deadline:
			d.t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// waitClosed delivers messages up to and including the one that reports the end
// of the terminal that was started with the given ID.
func (d *liveDesk) waitClosed(id string) {
	d.t.Helper()
	deadline := time.After(20 * time.Second)
	for {
		select {
		case msg := <-d.ch:
			d.deliver(msg)
			if closed, ok := msg.(PtyClosedMsg); ok && closed.WindowID == id {
				return
			}
		case <-deadline:
			d.t.Fatal("timed out waiting for the close message")
		}
	}
}

func (d *liveDesk) deliver(msg tea.Msg) {
	switch msg.(type) {
	case tea.WindowSizeMsg, tea.ColorProfileMsg, tea.EnvMsg:
		return // about the stand-in program, not about the desktop
	}
	d.update(msg)
}

// openWindow opens a window and waits for the prompt of its shell.
func (d *liveDesk) openWindow(command string, args ...string) *window.Window {
	d.t.Helper()
	d.m.openTerminalWindowWith(command, args, "", d.t.TempDir())
	d.m = completeAnimations(d.m)
	w := d.m.wm.FocusedWindow()
	if w == nil || d.m.terminals[w.ID] == nil {
		d.t.Fatal("window was not opened")
	}
	d.waitFor("the prompt", func() bool { return d.screen(w.ID) != "" })
	return w
}

// split splits the focused pane and returns the ID of the new one.
func (d *liveDesk) split() string {
	d.t.Helper()
	w := d.m.wm.FocusedWindow()
	before := w.FocusedPane
	d.m.splitPane(window.SplitHorizontal)
	if w.FocusedPane == before {
		d.t.Fatal("pane was not split")
	}
	d.waitFor("the prompt", func() bool { return d.screen(w.FocusedPane) != "" })
	return w.FocusedPane
}

func (d *liveDesk) typeLine(id, line string) {
	d.m.terminals[id].WriteInput([]byte(line + "\r"))
}

// waitAnswer checks that the shell in the terminal still runs commands.
func (d *liveDesk) waitAnswer(id string) {
	d.t.Helper()
	d.answers++
	d.typeLine(id, fmt.Sprintf("echo alive-$((100+%d))", d.answers))
	answer := fmt.Sprintf("alive-%d", 100+d.answers)
	d.waitFor("the shell to answer", func() bool { return strings.Contains(d.screen(id), answer) })
}

func (d *liveDesk) screen(id string) string {
	term := d.m.terminals[id]
	if term == nil {
		return ""
	}
	var lines []string
	rows, _, _ := term.SnapshotScreen()
	for _, row := range rows {
		var sb strings.Builder
		for _, c := range row {
			sb.WriteString(c.Content)
		}
		if line := strings.TrimSpace(sb.String()); line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

// savedWindow returns what a workspace save would record for the only window.
func (d *liveDesk) savedWindow() workspace.WindowState {
	d.t.Helper()
	windows := d.m.captureWorkspaceState().Windows
	if len(windows) != 1 {
		d.t.Fatalf("%d windows would be saved, want 1", len(windows))
	}
	return windows[0]
}

// closeWindow closes the focused window from the keyboard.
func (d *liveDesk) closeWindow() {
	d.t.Helper()
	d.prefix(tea.Key{Code: 'w', Text: "w"})
	if d.m.confirmClose == nil {
		d.t.Fatal("no question whether to close the window")
	}
	d.press(tea.Key{Code: 'y', Text: "y"})
}

// checkForgotten checks that nothing is kept for the given terminals.
func (d *liveDesk) checkForgotten(ids ...string) {
	d.t.Helper()
	for _, id := range ids {
		_, terminal := d.m.terminals[id]
		_, created := d.m.termCreatedAt[id]
		_, output := d.m.termHasOutput[id]
		_, buffer := d.m.windowBuffers[id]
		_, redirect := d.m.paneRedirect[id]
		_, geometry := kittyWindowGeom.Load(id)
		if terminal || created || output || buffer || redirect || geometry {
			d.t.Errorf("kept for %s: terminal %v, creation time %v, output flag %v, buffer %v, redirect %v, geometry %v",
				id, terminal, created, output, buffer, redirect, geometry)
		}
	}
}

func TestPaneExitLeavesOtherWindowsAlone(t *testing.T) {
	d := newLiveDesk(t)
	a := d.openWindow("/bin/sh")
	aPane := d.split()
	b := d.openWindow("/bin/sh")
	d.split()

	d.typeLine(aPane, "exit")
	d.waitClosed(aPane)

	if !b.IsSplit() || b.SplitRoot.PaneCount() != 2 {
		t.Fatal("the exit of a pane closed a live pane of the focused window")
	}
	for _, id := range b.SplitRoot.AllTermIDs() {
		d.waitAnswer(id)
	}
	if a.IsSplit() {
		t.Error("the pane that exited is still shown")
	}
	d.waitAnswer(a.ID)
}

func TestPaneExitKeepsFocusedPane(t *testing.T) {
	d := newLiveDesk(t)
	w := d.openWindow("/bin/sh")
	second := d.split()
	third := d.split()

	d.typeLine(second, "exit")
	d.waitClosed(second)

	if w.FocusedPane != third {
		t.Errorf("focus moved from the pane in use (%s) to %s", third, w.FocusedPane)
	}
}

func TestClosingFirstPaneKeepsTheOthers(t *testing.T) {
	for _, panes := range []int{2, 3} {
		t.Run(fmt.Sprintf("%d panes", panes), func(t *testing.T) {
			d := newLiveDesk(t)
			w := d.openWindow("/bin/sh")
			for i := 1; i < panes; i++ {
				d.split()
			}
			w.FocusedPane = w.ID
			d.prefix(tea.Key{Code: 'x', Text: "x"})
			d.waitClosed(w.ID)

			if w.Exited || strings.Contains(w.Title, "[exited]") {
				t.Errorf("window marked as exited, title %q", w.Title)
			}
			// Enter closes an exited window and kills what runs in it.
			d.press(tea.Key{Code: tea.KeyEnter})
			d.m = completeAnimations(d.m)
			if d.m.wm.WindowByID(w.ID) == nil {
				t.Fatal("Enter closed the window")
			}
			id := w.ID
			if w.IsSplit() {
				id = w.FocusedPane
			}
			d.waitAnswer(id)
		})
	}
}

// Only the first pane runs the window's command, the others are shells.
func TestWindowWithoutItsProgramIsAShell(t *testing.T) {
	d := newLiveDesk(t)
	w := d.openWindow(script(t, "termdesk-fake", "echo ready; cat"), "--option")
	d.split()
	w.FocusedPane = w.ID
	d.prefix(tea.Key{Code: 'x', Text: "x"})
	d.waitClosed(w.ID)

	if saved := d.savedWindow(); saved.Command != "/bin/sh" || len(saved.Args) != 0 {
		t.Errorf("shell saved as %q %q", saved.Command, saved.Args)
	}
	d.m.signalAppsForCapture() // terminates a shell
	d.waitAnswer(w.ID)
}

func TestNewWallpaperProgramOutlivesTheOldOne(t *testing.T) {
	d := newLiveDesk(t)
	d.m.wallpaperMode = "program"
	d.m.wallpaperProgram = "/bin/cat"
	d.m.launchWallpaperTerminal()
	d.m.wallpaperLastLaunch = time.Time{} // a while ago
	d.m.wallpaperProgram = "/bin/cat -u"
	d.m.launchWallpaperTerminal()
	current := d.m.wallpaperTerminal
	d.waitClosed(wallpaperTermID)

	if d.m.wallpaperTerminal != current || current.IsClosed() {
		t.Error("the end of the old wallpaper program closed the new one")
	}
}

// script creates an executable shell script and returns its path.
func script(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// Like a window, a pane is saved with the command it was opened with, not with
// what the user runs in its shell. Only a running vim comes back as vim.
func TestPanesAreSavedLikeWindows(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the foreground command is read from /proc")
	}
	d := newLiveDesk(t)
	editor := script(t, "nvim", "cat")
	app := script(t, "app", "echo ready $1; cat")
	d.openWindow(app, "one")
	pane := d.split()
	for _, run := range []struct{ line, process, saved string }{
		{"sleep 1000", "sleep", "/bin/sh"},
		{editor, "nvim", "nvim"},
	} {
		d.typeLine(pane, run.line)
		d.waitFor(run.process, func() bool { return d.m.terminals[pane].ForegroundCommand() == run.process })
		saved := d.savedWindow()
		if first := saved.Panes[0]; first.Command != app || len(first.Args) != 1 || first.Args[0] != "one" {
			t.Errorf("pane of the window's command saved as %q %q", first.Command, first.Args)
		}
		if second := saved.Panes[1]; second.Command != run.saved || len(second.Args) != 0 {
			t.Errorf("shell running %s saved as %q %q, want %q", run.process, second.Command, second.Args, run.saved)
		}
		d.m.terminals[pane].WriteInput([]byte{3}) // Ctrl+C
		d.waitFor("the shell", func() bool { return d.m.terminals[pane].ForegroundCommand() == "sh" })
	}
}

func TestPaneRunningACommandSurvivesRestart(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the foreground command is read from /proc")
	}
	d := newLiveDesk(t)
	d.openWindow(script(t, "app", "echo ready $1; cat"), "one")
	pane := d.split()
	d.typeLine(pane, "sleep 1000")
	d.waitFor("sleep", func() bool { return d.m.terminals[pane].ForegroundCommand() == "sleep" })
	dir := t.TempDir()
	if err := workspace.SaveWorkspace(d.m.captureWorkspaceState(), dir); err != nil {
		t.Fatal(err)
	}
	state, err := workspace.LoadWorkspace(dir)
	if err != nil {
		t.Fatal(err)
	}

	d = newLiveDesk(t)
	d.m.restoreWorkspace(state, "")
	w := d.m.wm.Windows()[0]
	d.waitFor("the window's command", func() bool { return strings.Contains(d.screen(w.ID), "ready one") })
	d.waitAnswer(pane)
	if !w.IsSplit() || w.SplitRoot.PaneCount() != 2 {
		t.Error("the split layout was not restored")
	}
}

// Older versions saved the name of the process that was running in each pane.
func TestPanesOfOlderWorkspaceFilesAreRestored(t *testing.T) {
	d := newLiveDesk(t)
	tree := &window.SplitNode{Ratio: 0.5, Children: [2]*window.SplitNode{{TermID: "win"}, {TermID: "pane"}}}
	d.m.restoreWorkspace(&workspace.WorkspaceState{Windows: []workspace.WindowState{{
		ID: "win", Title: "old", Command: "/bin/sh", X: 1, Y: 1, Width: 100, Height: 30, Resizable: true,
		SplitTree: window.EncodeSplitTree(tree), FocusedPane: "pane",
		Panes: []workspace.PaneState{{TermID: "win", Command: "npm run dev"}, {TermID: "pane", Command: "npm run dev"}},
	}}}, "")
	for _, id := range []string{"win", "pane"} {
		if d.m.terminals[id] == nil {
			t.Fatalf("pane %q has no terminal", id)
		}
		d.waitAnswer(id)
	}
}

func TestClosingSplitWindowClosesAllPanes(t *testing.T) {
	for _, tiling := range []bool{false, true} {
		t.Run(fmt.Sprintf("tiling %v", tiling), func(t *testing.T) {
			d := newLiveDesk(t)
			d.m.tilingMode = tiling
			other := d.openWindow("/bin/sh")
			w := d.openWindow("/bin/sh")
			d.split()
			d.split()
			ids := w.SplitRoot.AllTermIDs()
			var terms []*terminal.Terminal
			for _, id := range ids {
				terms = append(terms, d.m.terminals[id])
			}

			d.closeWindow()
			d.m = completeAnimations(d.m)
			if d.m.wm.WindowByID(w.ID) != nil {
				t.Fatal("the window is still there")
			}
			for i, term := range terms {
				if !term.IsClosed() {
					t.Errorf("pane %d still runs without a window", i+1)
				}
			}
			d.checkForgotten(ids...)
			d.waitAnswer(other.ID)
		})
	}
}
