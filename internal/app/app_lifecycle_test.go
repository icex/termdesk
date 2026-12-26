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
	"github.com/icex/termdesk/internal/config"
	"github.com/icex/termdesk/internal/fileutil"
	"github.com/icex/termdesk/internal/terminal"
	"github.com/icex/termdesk/internal/window"
	"github.com/icex/termdesk/internal/workspace"
	"github.com/icex/termdesk/pkg/geometry"
)

// msgCollector takes the place of the running program: what the PTY goroutines
// send ends up in a channel, and the test decides when the model gets it.
type msgCollector struct{ ch chan tea.Msg }

func (c msgCollector) Init() tea.Cmd { return nil }
func (c msgCollector) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if run, ok := msg.(runMsg); ok {
		return c, run.cmd
	}
	c.ch <- msg
	return c, nil
}
func (c msgCollector) View() tea.View { return tea.NewView("") }

// runMsg makes the stand-in program run a command and collect its messages.
type runMsg struct{ cmd tea.Cmd }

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
		waitForSaves()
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

// run is update, but the commands of the model run, too.
func (d *liveDesk) run(msg tea.Msg) {
	ret, cmd := d.m.Update(msg)
	d.m = ret.(Model)
	d.m.progRef.p.Send(runMsg{cmd})
}

// runUntil runs what comes until cond holds.
func (d *liveDesk) runUntil(what string, cond func() bool) {
	d.t.Helper()
	for end := time.Now().Add(20 * time.Second); !cond(); {
		if time.Now().After(end) {
			d.t.Fatalf("no sign of %s, the screen shows\n%s", what, normalizeViewText(renderViewString(d.m)))
		}
		select {
		case msg := <-d.ch:
			if _, ok := msg.(tea.WindowSizeMsg); !ok { // that of the stand-in program
				d.run(msg)
			}
		case <-time.After(10 * time.Millisecond):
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

// inWorkspace makes a new directory the active workspace.
func (d *liveDesk) inWorkspace() string {
	d.t.Helper()
	dir := d.t.TempDir()
	d.t.Chdir(dir)
	d.m.activeWorkspacePath = workspace.GetWorkspacePath(dir)
	return dir
}

// switchTo opens the workspace in dir and waits until the old one is saved.
func (d *liveDesk) switchTo(dir string) {
	d.t.Helper()
	old, blocked, start := d.m.workspaceProjectDir(), d.m.workspaceSaveBlocked, time.Now()
	d.m.progRef.p.Send(runMsg{d.m.switchToWorkspace(workspace.GetWorkspacePath(dir))})
	if !blocked {
		waitSaved(d.t, old, start)
	}
}

// waitSaved waits for the end of a workspace save that began after start.
func waitSaved(t *testing.T, dir string, start time.Time) {
	t.Helper()
	path := workspace.GetWorkspacePath(dir)
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		saved := false
		_ = fileutil.WithLock(path, func() error { // held until the save is complete
			state, err := workspace.LoadWorkspace(dir)
			saved = err == nil && state != nil && !state.SavedAt.Before(start)
			return nil
		})
		if saved {
			return
		}
	}
	t.Fatalf("workspace %s was not saved", path)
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
		_, position := d.m.imageState.positions[id]
		if terminal || created || output || buffer || redirect || position {
			d.t.Errorf("kept for %s: terminal %v, creation time %v, output flag %v, buffer %v, redirect %v, image position %v",
				id, terminal, created, output, buffer, redirect, position)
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

func TestProgramEndsInBackgroundWorkspace(t *testing.T) {
	d := newLiveDesk(t)
	first, second := d.inWorkspace(), t.TempDir()
	w := d.openWindow("/bin/sh")
	d.m.terminals[w.ID].WriteInput([]byte("exit"))
	term := d.m.terminals[w.ID]
	d.switchTo(second)
	other := d.openWindow("/bin/sh")
	term.WriteInput([]byte("\r"))
	d.waitClosed(w.ID)
	d.waitAnswer(other.ID)

	d.switchTo(first)
	d.waitFor("the window to be marked as exited", func() bool { return w.Exited })
	d.press(tea.Key{Code: 'r', Text: "r"})
	d.waitAnswer(w.ID)
}

func TestPaneEndsInBackgroundWorkspace(t *testing.T) {
	d := newLiveDesk(t)
	first, second := d.inWorkspace(), t.TempDir()
	w := d.openWindow("/bin/sh")
	pane := d.split()
	term := d.m.terminals[pane]
	d.switchTo(second)
	term.WriteInput([]byte("exit\r"))
	d.waitClosed(pane)

	d.switchTo(first)
	d.waitFor("the dead pane to go away", func() bool { return !w.IsSplit() })
	d.waitAnswer(w.ID)
}

// Copies of a workspace file have windows with the same IDs.
func TestProgramEndsNextToItsCopy(t *testing.T) {
	d := newLiveDesk(t)
	d.inWorkspace()
	w := d.openWindow("/bin/sh")
	term, second := d.m.terminals[w.ID], t.TempDir()
	if err := workspace.SaveWorkspace(d.m.captureWorkspaceState(), second); err != nil {
		t.Fatal(err)
	}
	d.switchTo(second)
	term.WriteInput([]byte("exit\r"))
	d.waitClosed(w.ID)

	if d.m.wm.WindowByID(w.ID).Exited {
		t.Error("the window with the same ID in the active workspace is marked as exited")
	}
	d.waitAnswer(w.ID)
}

func TestLastPaneEndsAfterWorkspaceSwitch(t *testing.T) {
	d := newLiveDesk(t)
	first, second := d.inWorkspace(), t.TempDir()
	w := d.openWindow("/bin/sh")
	pane := d.split()
	w.FocusedPane = w.ID
	d.prefix(tea.Key{Code: 'x', Text: "x"})
	d.waitClosed(w.ID)
	d.switchTo(second)
	d.switchTo(first)

	d.typeLine(w.ID, "exit")
	d.waitClosed(pane)
	if !w.Exited {
		t.Error("the window still looks alive")
	}
}

func TestInputModeAfterWorkspaceSwitch(t *testing.T) {
	d := newLiveDesk(t)
	first, second, third := d.inWorkspace(), t.TempDir(), t.TempDir()
	d.openWindow("/bin/sh")
	check := func(when string, want InputMode) {
		t.Helper()
		if d.m.inputMode != want || d.m.copySnapshot != nil {
			t.Errorf("%s: input mode %v (copying: %v), want %v", when, d.m.inputMode, d.m.copySnapshot != nil, want)
		}
	}
	check("with a shell", ModeTerminal)
	d.switchTo(second)
	check("in an empty workspace", ModeNormal)
	d.switchTo(first)
	check("back at the shell", ModeTerminal)

	d.m.enterCopyModeForFocusedWindow()
	d.switchTo(second)
	check("after copy mode, in an empty workspace", ModeNormal)
	d.switchTo(first)
	check("after copy mode, back at the shell", ModeTerminal)

	start := time.Now()
	d.m.createNewWorkspace("new", third)
	waitSaved(t, first, start)
	check("in a new workspace", ModeNormal)
}

func TestSwitchToUnreadableWorkspaceKeepsItsFile(t *testing.T) {
	d := newLiveDesk(t)
	d.inWorkspace()
	dir := t.TempDir()
	path := workspace.GetWorkspacePath(dir)
	const damaged = "version = 99\nmy windows, damaged by a bad edit\n"
	if err := os.WriteFile(path, []byte(damaged), 0o600); err != nil {
		t.Fatal(err)
	}
	d.switchTo(dir)
	d.openWindow("/bin/sh")

	if err := workspace.SaveWorkspace(d.m.captureWorkspaceState(), d.m.workspaceProjectDir()); err == nil {
		t.Error("the auto-save was not refused")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != damaged {
		t.Errorf("the unreadable file was replaced with %q (%v)", data, err)
	}
}

// A file that cannot be loaded has to be repaired or approved, and the workspace
// opened again.
func TestReopeningLoadsRepairedWorkspace(t *testing.T) {
	for _, visitOther := range []bool{false, true} {
		t.Run(fmt.Sprintf("visit other workspace %v", visitOther), func(t *testing.T) {
			d := newLiveDesk(t)
			first, second := d.inWorkspace(), t.TempDir()
			saved := d.openWindow("/bin/sh")
			state := d.m.captureWorkspaceState()
			path := workspace.GetWorkspacePath(second)
			if err := os.WriteFile(path, []byte("damaged"), 0o600); err != nil {
				t.Fatal(err)
			}
			d.switchTo(second)
			opened := d.openWindow("/bin/sh") // to repair the file in
			if err := workspace.SaveWorkspace(state, second); err != nil {
				t.Fatal(err)
			}
			if visitOther {
				d.switchTo(first)
			}
			d.switchTo(second)

			if d.m.workspaceSaveBlocked {
				t.Error("the workspace is still not saved")
			}
			if d.m.wm.WindowByID(saved.ID) == nil {
				t.Fatal("the repaired file was not loaded")
			}
			d.waitAnswer(saved.ID)
			d.waitAnswer(opened.ID)
		})
	}
}

// What the user types after closing a window is for the one that gets the focus, although
// the closed one can still be seen for a moment.
func TestTypingWhileWindowCloses(t *testing.T) {
	for _, kind := range []string{"running", "exited", "split", "tiled"} {
		t.Run(kind, func(t *testing.T) {
			d := newLiveDesk(t)
			d.m.tilingMode = kind == "tiled"
			next, closed := d.openWindow("/bin/sh"), d.openWindow("/bin/sh")
			parts := []string{"title", "content"} // of the closed window
			closed.Title, closed.TitleLocked = parts[0], true
			d.typeLine(closed.ID, "echo cont''ent")
			d.waitFor("the content", func() bool { return strings.Contains(d.screen(closed.ID), "content") })
			switch kind {
			case "exited":
				d.typeLine(closed.ID, "exit")
				d.waitFor("the end of the shell", func() bool { return closed.Exited })
				d.prefix(tea.Key{Code: 'w', Text: "w"})
			case "split":
				parts = append(parts, "other pane")
				pane := d.split()
				d.typeLine(pane, "echo oth''er pane")
				d.waitFor("the other content", func() bool { return strings.Contains(d.screen(pane), "other pane") })
				fallthrough
			default:
				d.closeWindow()
			}
			drawn := func(part string) bool { return strings.Contains(normalizeViewText(renderViewString(d.m)), part) }
			for _, part := range parts {
				if !drawn(part) {
					t.Errorf("the %s of the closed window is not drawn:\n%s", part, normalizeViewText(renderViewString(d.m)))
				}
			}
			for _, r := range "echo ty''ped" {
				d.press(letter(r))
			}
			d.press(tea.Key{Code: tea.KeyEnter})
			d.waitFor("the text in the next window", func() bool { return strings.Contains(d.screen(next.ID), "typed") })

			d.m = completeAnimations(d.m)
			for _, part := range parts {
				if drawn(part) {
					t.Errorf("the %s of the closed window is still drawn", part)
				}
			}
		})
	}
}

func TestClosedWindowShrinks(t *testing.T) {
	m := setupReadyModel()
	w := window.NewWindow("w", "title", geometry.Rect{X: 30, Y: 5, Width: 40, Height: 12}, nil)
	picture := m.pictureOf(w)
	for _, row := range picture.content.Cells {
		for x := range row {
			row[x].Char = 'c'
		}
	}
	for _, rect := range []geometry.Rect{w.Rect, {X: 40, Y: 8, Width: 20, Height: 6}, {X: 48, Y: 10, Width: 4, Height: 3}, {X: 49, Y: 11, Width: 1, Height: 1}, {X: -5, Y: -2, Width: 20, Height: 6}, {X: 70, Y: 18, Width: 20, Height: 6}} {
		buf := NewBuffer(80, 20, "#000000")
		buf.FillRectC(geometry.Rect{Width: 80, Height: 20}, '.', nil, nil)
		picture.draw(buf, rect, m.theme)
		inside := rect
		inside.X, inside.Y, inside.Width, inside.Height = rect.X+1, rect.Y+1, rect.Width-2, rect.Height-2
		for y, row := range buf.Cells {
			for x, cell := range row {
				at := geometry.Point{X: x, Y: y}
				if want := inside.Contains(at); want != (cell.Char == 'c') {
					t.Fatalf("%v: %q at %v", rect, cell.Char, at)
				}
				if small := rect.Width < 3; (rect.Contains(at) && !small) == (cell.Char == '.') {
					t.Fatalf("%v: %q at %v", rect, cell.Char, at)
				}
			}
		}
	}
}

func TestClosingMinimizedWindowDrawsNothing(t *testing.T) {
	m := setupReadyModel()
	m.animationsOn = true
	m.openDemoWindow()
	m = completeAnimations(m)
	w := m.wm.FocusedWindow()
	m.minimizeWindow(w)
	m = completeAnimations(m)
	m.confirmClose = &ConfirmDialog{WindowID: w.ID}
	ret, _ := m.confirmAccept()
	if m = ret.(Model); m.hasActiveAnimations() || m.wm.Count() != 0 {
		t.Errorf("%d animations, %d windows", len(m.animations), m.wm.Count())
	}
}

func TestWorkspaceSwitchWhileWindowCloses(t *testing.T) {
	for _, tiling := range []bool{false, true} {
		t.Run(fmt.Sprintf("tiling %v", tiling), func(t *testing.T) {
			d := newLiveDesk(t)
			d.m.tilingMode = tiling
			first, second := d.inWorkspace(), t.TempDir()
			d.openWindow("/bin/sh")
			w := d.openWindow("/bin/sh")
			term := d.m.terminals[w.ID]
			d.closeWindow()
			if !d.m.hasActiveAnimations() {
				t.Fatal("closing is not animated")
			}

			d.switchTo(second)
			if !term.IsClosed() {
				t.Error("the program of the closed window still runs in the background")
			}
			if d.m.hasActiveAnimations() {
				t.Error("the closed window is drawn in the other workspace")
			}
			d.switchTo(first)
			if d.m.wm.WindowByID(w.ID) != nil {
				t.Error("the closed window is back")
			}
		})
	}
}

// The dialog starts in the current directory, which is that of the active workspace.
func TestNewWorkspaceInActiveOneKeepsItsWindows(t *testing.T) {
	d := newLiveDesk(t)
	d.inWorkspace()
	w := d.openWindow("/bin/sh")
	d.m.newWorkspaceDialog = makeNewWorkspaceDialog("")
	d.press(tea.Key{Code: 'n', Text: "n"}, tea.Key{Code: tea.KeyTab}, tea.Key{Code: tea.KeyTab}, tea.Key{Code: tea.KeyEnter})

	if d.m.newWorkspaceDialog != nil {
		t.Fatal("the dialog is still open")
	}
	if d.m.wm.WindowByID(w.ID) == nil {
		t.Fatal("the open window is out of reach")
	}
	d.waitAnswer(w.ID)
}

func TestOutputAndBellInBackgroundWorkspace(t *testing.T) {
	d := newLiveDesk(t)
	d.inWorkspace()
	single, split := d.openWindow("/bin/sh"), d.openWindow("/bin/sh")
	pane := d.split()
	focused := d.openWindow("/bin/sh")
	d.switchTo(t.TempDir())
	redraws := d.m.cache.updateGen
	for _, id := range []string{single.ID, pane, focused.ID} {
		d.update(PtyOutputMsg{WindowID: id})
	}
	if d.m.cache.updateGen != redraws {
		t.Error("output that is not on the screen redraws the screen")
	}
	for _, id := range []string{single.ID, pane, focused.ID} {
		d.update(BellMsg{WindowID: id})
	}
	if !single.HasActivity || !single.HasBell {
		t.Errorf("window not marked: activity %v, bell %v", single.HasActivity, single.HasBell)
	}
	if !split.HasActivity || !split.HasBell {
		t.Errorf("split window not marked: activity %v, bell %v", split.HasActivity, split.HasBell)
	}
	if focused.HasActivity || focused.HasBell {
		t.Error("the window that will be in use again is marked")
	}

	redraws = d.m.cache.updateGen
	d.update(PtyOutputMsg{WindowID: wallpaperTermID})
	if d.m.cache.updateGen == redraws {
		t.Error("the wallpaper is not redrawn")
	}
	d.update(PtyOutputMsg{WindowID: "closed"})
	d.checkForgotten("closed")
}

// A pane has no terminal if its shell could not be started when it was restored.
func TestLastPaneWithoutTerminal(t *testing.T) {
	d := newLiveDesk(t)
	w := d.openWindow("/bin/sh")
	pane := d.split()
	d.m.closeTerminal(pane)
	w.FocusedPane = w.ID
	d.prefix(tea.Key{Code: 'x', Text: "x"})
	d.closeWindow()
	d.m = completeAnimations(d.m)
	if len(d.m.wm.Windows()) != 0 {
		t.Error("the window cannot be closed")
	}
}

const kittyImage = `\033_Ga=T,f=24,s=1,v=1,c=4,r=2,i=7;AAAA\033\\`

// The pane that is left becomes the terminal of the window, with its ID.
func TestLastPaneActsAsItsWindow(t *testing.T) {
	t.Setenv("TERMDESK_GRAPHICS", "kitty")
	d := newLiveDesk(t)
	w := d.openWindow("/bin/sh")
	pane := d.split()
	w.FocusedPane = w.ID
	d.prefix(tea.Key{Code: 'x', Text: "x"})
	d.waitClosed(w.ID)
	d.openWindow("/bin/sh") // takes the focus

	d.typeLine(w.ID, "printf '\\a"+kittyImage+"'")
	d.waitFor("a bell mark", func() bool { return w.HasBell })
	d.waitFor("the image", d.m.kittyPass.HasPlacements)
	d.m.refreshKittyPlacements()
	if !d.m.kittyPass.HasPlacements() {
		t.Error("the image is gone")
	}

	d.m.wm.FocusWindow(w.ID)
	d.closeWindow()
	d.m = completeAnimations(d.m)
	d.checkForgotten(w.ID, pane)
}

// What the user types while a session starts is meant for the windows that are about to
// be there. On the empty desktop its letters would open the launcher or a new window.
func TestTypingWaitsForWorkspace(t *testing.T) {
	for name, before := range map[string]string{"saved workspace": "echo new-", "auto-start": "echo new-", "just before auto-start": ""} {
		t.Run(name, func(t *testing.T) {
			d := newLiveDesk(t)
			var project *config.ProjectConfig
			if name != "saved workspace" {
				project = &config.ProjectConfig{ProjectDir: t.TempDir(), AutoStart: []config.AutoStartItem{{Command: "/bin/sh"}}}
			} else {
				d.openWindow("")
				if err := workspace.SaveWorkspace(d.m.captureWorkspaceState(), ""); err != nil {
					t.Fatal(err)
				}
				d.m.closeAllTerminals()
			}

			program := d.m.progRef
			d.m = New()
			d.m.tour.Skip()
			d.m.progRef, d.m.projectConfig, d.m.defaultTerminalMode = program, project, true
			d.update(tea.WindowSizeMsg{Width: 120, Height: 40})
			typeText := func(text string) {
				for _, r := range text {
					d.press(tea.Key{Code: r, Text: string(r)})
				}
			}
			if before != "" {
				typeText(before)
				d.update(tea.PasteMsg{Content: "$((40+2))"})
			}

			d.m.lastWindowSizeAt = time.Now().Add(-time.Second) // the size has settled
			ret, cmd := d.m.Update(WorkspaceRestoreMsg{})
			d.m = ret.(Model)
			if before == "" {
				typeText("echo new-42")
			}
			typeText("-quick")
			if project != nil {
				if _, _, err := d.m.pauseForRestart(); err == nil {
					t.Error("another build would go on without what was typed")
				}
				d.update(cmd())
			}
			d.press(tea.Key{Code: tea.KeyEnter})

			if n := d.m.wm.Count(); n != 1 || d.m.hasActiveOverlay() {
				t.Fatalf("there are %d windows, and an overlay: %v", n, d.m.hasActiveOverlay())
			}
			id := d.m.wm.FocusedWindow().ID
			d.waitFor("the command to run", func() bool { return strings.Contains(d.screen(id), "new-42-quick") })
		})
	}
}

// Right after its start a shell takes the lines of a paste for commands: only with its
// prompt it asks for marks around them. What the user does next stays behind the paste.
func TestPasteWaitsForPrompt(t *testing.T) {
	const slow, never = `sleep 0.3; printf '\033[?2004h'; exec cat -v`, `exec cat -v`
	for name, tt := range map[string]struct{ script, paste, want string }{
		"shell":                 {slow, "one\rtwo\r", "^[[200~one\ntwo\n^[[201~typed"},
		"one line":              {slow, "one", "onetyped"},
		"program without marks": {never, "one\rtwo\r", "one\ntwo\ntyped"},
	} {
		for _, how := range []string{"host", "clipboard", "history", "copy mode", "clipboard of the host"} {
			if tt.script == never && how != "host" {
				continue // it takes two seconds
			}
			t.Run(name+", "+how, func(t *testing.T) {
				d := newLiveDesk(t)
				run := d.run
				other := d.openWindow("")
				other.Rect = geometry.Rect{Y: 30, Width: 40, Height: 8}
				d.m.openTerminalWindowWith("/bin/sh", []string{"-c", "stty -echo; " + tt.script}, "", d.t.TempDir())
				w := d.m.wm.FocusedWindow()
				w.Rect = geometry.Rect{Y: 1, Width: 60, Height: 20}
				term := d.m.terminals[w.ID]
				time.Sleep(100 * time.Millisecond) // until the terminal does not echo any more

				switch how {
				case "host":
					run(tea.PasteMsg{Content: tt.paste})
				case "clipboard", "history", "copy mode":
					d.m.clipboard.Copy(tt.paste)
					run(tea.KeyPressMsg{Code: 'a', Mod: tea.ModCtrl})
					for _, r := range map[string]string{"clipboard": "]", "history": "y\r", "copy mode": "cp"}[how] {
						run(tea.KeyPressMsg{Code: r, Text: strings.TrimSpace(string(r))})
					}
				default:
					if cmd := d.m.requestClipboardPaste(); cmd == nil {
						t.Fatal("the clipboard is not asked for")
					}
					run(tea.ClipboardMsg{Content: tt.paste})
				}
				if waits := tt.paste != "one"; len(d.m.typedEarly) > 0 != waits {
					t.Errorf("the paste waits: %v, want %v", !waits, waits)
				} else if waits {
					if _, _, err := d.m.pauseForRestart(); err == nil {
						t.Error("another build would go on without the paste")
					}
				}
				for _, r := range "typed\r" {
					run(tea.KeyPressMsg{Code: r, Text: strings.TrimSpace(string(r))})
				}
				click := tea.Mouse{X: 10, Y: 34, Button: tea.MouseLeft}
				run(tea.MouseClickMsg(click))
				run(tea.MouseReleaseMsg(click))

				d.runUntil("what is typed next", func() bool { return strings.Contains(d.screen(w.ID), "typed") })
				if got := d.screen(w.ID); got != tt.want {
					t.Errorf("the program gets %q, want %q", got, tt.want)
				}
				d.runUntil("the click", func() bool { return d.m.wm.FocusedWindow() == other })
				if term.IsClosed() || len(d.m.typedEarly) > 0 {
					t.Errorf("%d messages still wait", len(d.m.typedEarly))
				}
			})
		}
	}
}

// A program ends while a paste waits for its prompt, like ssh for a host that cannot be
// reached. What the user has typed by then is not for another program, and does not close
// the window that tells what has happened.
func TestPasteIntoProgramThatFails(t *testing.T) {
	for _, where := range []string{"window", "pane", "quake terminal"} {
		t.Run(where, func(t *testing.T) {
			d := newLiveDesk(t)
			other := d.openWindow("")
			other.Rect = geometry.Rect{Y: 30, Width: 40, Height: 8}
			shell := filepath.Join(t.TempDir(), "shell")
			if err := os.WriteFile(shell, []byte("#!/bin/sh\nsleep 0.3\necho unreachable\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("SHELL", shell)
			switch where {
			case "window":
				d.m.openTerminalWindowWith("", nil, "", t.TempDir())
				d.m.wm.FocusedWindow().Rect = geometry.Rect{Y: 1, Width: 60, Height: 20}
			case "pane":
				d.m.splitPane(window.SplitHorizontal)
			default:
				d.m.toggleQuakeTerminal()
			}
			term := d.m.pasteTarget()
			w := d.m.wm.FocusedWindow()

			d.run(tea.PasteMsg{Content: "one\ntwo\n"})
			typeLine := func(text string) {
				for _, r := range text + "\r" {
					d.run(tea.KeyPressMsg{Code: r, Text: strings.TrimRight(string(r), "\r")})
				}
			}
			typeLine("run echo secret")
			if where == "window" {
				click := tea.Mouse{X: 10, Y: 34, Button: tea.MouseLeft}
				d.run(tea.MouseClickMsg(click))
				d.run(tea.MouseReleaseMsg(click))
			}
			if len(d.m.typedEarly) == 0 || d.m.pasteTarget() != term {
				t.Fatal("nothing waits for the program")
			}
			d.runUntil("the end of the program", func() bool { return w.Exited || where != "window" && d.m.pasteTarget() != term })
			typeLine("echo for-the-shell")
			d.runUntil("what is typed then", func() bool { return strings.Contains(d.screen(other.ID), "\nfor-the-shell") })

			if got := d.screen(other.ID); strings.Contains(got, "secret") {
				t.Errorf("another shell has got what was typed for the program: %q", got)
			}
			if where != "window" {
				return
			}
			if got := d.screen(w.ID); d.m.wm.WindowByID(w.ID) != w || got != "unreachable" {
				t.Errorf("the window shows %q, want what the program has printed", got)
			}
			d.m.wm.FocusWindow(w.ID)
			if d.run(tea.PasteMsg{Content: "one\ntwo\n"}); len(d.m.typedEarly) > 0 {
				t.Error("a paste waits for the program that has ended")
			}
		})
	}
}

// The quake terminal belongs to no workspace, so copy mode works there in each of them.
func TestQuakeTerminalInOtherWorkspaces(t *testing.T) {
	d := newLiveDesk(t)
	home := d.inWorkspace()
	d.openWindow("")
	check := func(where string) {
		t.Helper()
		d.m.toggleQuakeTerminal()
		quake := d.m.quakeTerminal
		quake.WriteInput([]byte("clear; seq 1 200; echo " + where + "\r"))
		d.waitFor("the output", func() bool { return strings.Contains(quake.CaptureBufferText(), "\n"+where) })
		d.prefix(letter('c'))
		if snap := d.m.copySnapshot; d.m.inputMode != ModeCopy || snap == nil || snap.term != quake {
			t.Errorf("%s: no copy mode in the quake terminal, mode %v", where, d.m.inputMode)
		}
		d.press(letter('q'))
		d.m.toggleQuakeTerminal()
	}
	check("home")
	d.switchTo(t.TempDir())
	check("elsewhere")

	d.m.toggleQuakeTerminal()
	d.typeLine(quakeTermID, "exit")
	d.waitClosed(quakeTermID)
	check("elsewhere-again")
	d.switchTo(home)
	check("home-again")
}
