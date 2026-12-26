package app

import (
	"bytes"
	"encoding/gob"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"golang.org/x/sys/unix"

	"github.com/icex/termdesk/internal/clientenv"
	"github.com/icex/termdesk/internal/clipboard"
	"github.com/icex/termdesk/internal/config"
	"github.com/icex/termdesk/internal/handover"
	"github.com/icex/termdesk/internal/terminal"
	"github.com/icex/termdesk/internal/window"
	"github.com/icex/termdesk/internal/workspace"
)

// setupDesktop returns a model whose first start is long ago.
func setupDesktop(t *testing.T) Model {
	t.Helper()
	path := withTestConfig(t)
	if err := os.WriteFile(path, []byte("tour_completed = true\nanimations = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := setupReadyModel()
	m.workspaceRestorePending = false
	m.activeWorkspacePath = filepath.Join(filepath.Dir(path), "project", ".termdesk-workspace.toml")
	return m
}

func waitForText(t *testing.T, term *terminal.Terminal, text string) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !strings.Contains(term.CaptureFullBuffer(1000), text); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("waited in vain for %q, the terminal shows %q", text, term.CaptureFullBuffer(1000))
		}
	}
}

// openEcho opens a window with a program that repeats what is typed.
func openEcho(t *testing.T, m *Model, name string) *window.Window {
	t.Helper()
	const script = `echo "$0 ready"; while read -r line; do echo "$0 got $line"; done; echo "$0 ends"`
	m.openTerminalWindowWith("/bin/sh", []string{"-c", script, name}, name, "")
	w := m.wm.FocusedWindow()
	run(t, m.terminals[w.ID])
	waitForText(t, m.terminals[w.ID], name+" ready")
	return w
}

// run reads the output of a terminal, as spawnPTYReader does.
func run(t *testing.T, term *terminal.Terminal) {
	t.Helper()
	t.Cleanup(func() { term.Close() })
	go func() {
		buf := make([]byte, 32768)
		for {
			if _, err := term.ReadOnce(buf); err != nil {
				return
			}
		}
	}()
}

// handOver passes the state on as a file would. Here both models live in one
// process, so the new one gets descriptors of its own.
func handOver(t *testing.T, s handover.App) handover.App {
	t.Helper()
	var file bytes.Buffer
	if err := gob.NewEncoder(&file).Encode(s); err != nil {
		t.Fatal(err)
	}
	var got handover.App
	if err := gob.NewDecoder(&file).Decode(&got); err != nil {
		t.Fatal(err)
	}
	inherit := func(term *handover.Terminal) {
		fd, err := unix.FcntlInt(uintptr(term.Fd), unix.F_DUPFD_CLOEXEC, 3)
		if err != nil {
			t.Fatal(err)
		}
		term.Fd = fd
	}
	for _, ws := range append(got.Background, got.Active) {
		for id, term := range ws.Terminals {
			inherit(&term)
			ws.Terminals[id] = term
		}
	}
	if got.Quake != nil {
		inherit(got.Quake)
	}
	return got
}

// restarted returns the model that goes on in place of m.
func restarted(t *testing.T, m *Model, change func(*handover.App)) Model {
	t.Helper()
	s, _, err := m.pauseForRestart()
	if err != nil {
		t.Fatal(err)
	}
	s = handOver(t, s)
	if change != nil {
		change(&s)
	}
	next := NewResumed(s, terminal.Adopt)
	for _, term := range next.terminals {
		run(t, term)
	}
	for _, bg := range next.backgroundWorkspaces {
		for _, term := range bg.terminals {
			run(t, term)
		}
	}
	return next
}

// screen returns a frame without the menu bar, which has a clock.
func screen(m Model) string {
	m.cache.updateGen++
	_, frame, _ := strings.Cut(renderViewString(m), "\n")
	return frame
}

func TestRestartKeepsDesktop(t *testing.T) {
	m := setupDesktop(t)
	const other = "/other/.termdesk-workspace.toml"
	hidden := openEcho(t, &m, "hidden")
	m.backgroundWorkspaces[other] = &backgroundWorkspace{wm: m.wm, terminals: m.terminals, saveBlocked: true}
	m.wm = window.NewManager(m.width, m.height)
	m.terminals = make(map[string]*terminal.Terminal)
	m.updateDockReserved()

	exited := openEcho(t, &m, "exited")
	m.terminals[exited.ID].SendText("\x04")
	waitForText(t, m.terminals[exited.ID], "exited ends")
	m = update(m, PtyClosedMsg{WindowID: exited.ID, term: m.terminals[exited.ID]})
	minimized := openEcho(t, &m, "minimized")
	m.minimizeWindow(minimized)
	maximized := openEcho(t, &m, "maximized")
	window.Maximize(maximized, m.wm.WorkArea())
	snapped := openEcho(t, &m, "snapped")
	window.SnapLeft(snapped, m.wm.WorkArea())
	renamed := openEcho(t, &m, "first name")
	renamed.Title, renamed.TitleLocked, renamed.ThemeOverride = "second name", true, "Nord"
	split := openEcho(t, &m, "split")
	m.splitPane(window.SplitHorizontal)
	split.SplitRoot.Ratio = 1.0 / 3
	pane := split.FocusedPane
	run(t, m.terminals[pane])
	m.resizeAllTerminals()
	exited.HasNotification, minimized.HasBell, snapped.HasActivity = true, true, true
	m.quakeHeightPct = 55
	m.toggleQuakeTerminal()
	run(t, m.quakeTerminal)
	m.quakeTerminal.SendText("echo quake $((6*7))\r")
	waitForText(t, m.quakeTerminal, "quake 42")
	m.updateDockRunning()
	m.wm.FocusWindow(snapped.ID) // now the dock has another order than the windows
	m.openDemoWindow()           // its program could not be started
	m.wm.FocusedWindow().TitleBarHeight = 1
	m.wm.FocusWindow(snapped.ID)

	m.syncPanes, m.tilingLayout, m.tileSpawnPreset, m.workspaceSaveBlocked = true, "rows", "left", true
	m.menuBar.SetSyncPanesLabel(true)
	m.syncTilingMenuLabel()
	m.clipboard.Copy("older")
	m.clipboard.Copy("newer")
	m.clipboard.SetSelectedName(1, "name")

	m.updateDockRunning()
	before := screen(m)
	next := restarted(t, &m, nil)
	workArea := next.wm.WorkArea()
	if got := screen(next); got != before {
		t.Errorf("the desktop looks like this:\n%s\nbefore:\n%s", normalizeViewText(got), normalizeViewText(before))
	}
	next = update(next, tea.WindowSizeMsg{Width: m.width, Height: m.height}) // the first message of any start
	if got := screen(next); got != before {
		t.Errorf("then the desktop looks like this:\n%s\nbefore:\n%s", normalizeViewText(got), normalizeViewText(before))
	}

	same := func(what string, got, want any) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v, want %+v", what, got, want)
		}
	}
	same("windows", next.wm.Windows(), m.wm.Windows())
	same("focus", next.wm.FocusedWindow().ID, snapped.ID)
	same("menus", next.menuBar.Menus, m.menuBar.Menus)
	same("work area", workArea, m.wm.WorkArea())
	same("workspace", next.activeWorkspacePath, m.activeWorkspacePath)
	same("workspace widget", next.workspaceWidget.DisplayName, "project")
	same("save blocked", next.workspaceSaveBlocked, true)
	same("clipboard", next.clipboard.HistoryEntries(), []clipboard.Entry{{Text: "newer"}, {Text: "older", Name: "name"}})
	same("modes", []any{next.inputMode, next.quakeReturnMode, next.syncPanes, next.tilingMode, next.tilingLayout, next.tileSpawnPreset},
		[]any{ModeTerminal, ModeTerminal, true, false, "rows", "left"})
	same("quake", []any{next.quakeVisible, next.quakeAnimating(), next.quakeHeightPct}, []any{true, false, m.quakeHeightPct})
	bg := next.backgroundWorkspaces[other]
	if bg == nil {
		t.Fatal("the background workspace is gone")
	}
	same("background windows", bg.wm.Windows(), []*window.Window{hidden})
	same("background save blocked", bg.saveBlocked, true)
	for id, name := range map[string]string{minimized.ID: "minimized", maximized.ID: "maximized", snapped.ID: "snapped", renamed.ID: "first name", split.ID: "split"} {
		next.terminals[id].SendText("this\r")
		waitForText(t, next.terminals[id], name+" got this")
	}
	bg.terminals[hidden.ID].SendText("this\r")
	waitForText(t, bg.terminals[hidden.ID], "hidden got this")
	next.terminals[pane].SendText("echo pane $((6*7))\r")
	waitForText(t, next.terminals[pane], "pane 42")
	next.quakeTerminal.SendText("echo again $((6*7))\r")
	waitForText(t, next.quakeTerminal, "again 42")
	waitForText(t, next.terminals[exited.ID], "exited ends")

	for id := range m.terminals {
		same("background color", next.terminals[id].BackgroundColor(), m.terminals[id].BackgroundColor())
	}

	next.toggleQuakeTerminal()
	same("mode after the quake terminal", next.inputMode, ModeTerminal)
	added := window.NewWindow("new", "", snapped.Rect, nil)
	next.wm.AddWindow(added)
	if added.ZIndex <= snapped.ZIndex {
		t.Error("a new window is behind an old one")
	}
}

// A terminal that cannot be restored costs its screen, but no program.
func TestRestartWithDamagedState(t *testing.T) {
	m := setupDesktop(t)
	good, damaged, gone := openEcho(t, &m, "good"), openEcho(t, &m, "damaged"), openEcho(t, &m, "gone")
	m.toggleQuakeTerminal()
	run(t, m.quakeTerminal)
	next := restarted(t, &m, func(s *handover.App) {
		term := s.Active.Terminals[damaged.ID]
		term.Emulator.Main.Cells = nil
		s.Active.Terminals[damaged.ID] = term
		s.Active.Terminals[gone.ID] = handover.Terminal{Fd: -1, Cols: 20, Rows: 5}
		s.Quake = &handover.Terminal{Fd: -1, Cols: 20, Rows: 5}
	})
	waitForText(t, next.terminals[good.ID], "good ready")
	for id, name := range map[string]string{good.ID: "good", damaged.ID: "damaged"} {
		next.terminals[id].SendText("this\r")
		waitForText(t, next.terminals[id], name+" got this")
	}
	if w := next.wm.WindowByID(gone.ID); w == nil || !w.Exited {
		t.Error("a window without a terminal does not look like that")
	}
	if next.quakeVisible || next.quakeTerminal != nil {
		t.Error("the quake terminal is open without a program")
	}
	if text := normalizeViewText(screen(next)); !strings.Contains(text, "gone [exited]") {
		t.Errorf("the desktop looks like this:\n%s", text)
	}
}

func TestFailedRestartContinues(t *testing.T) {
	m := setupDesktop(t)
	w := openEcho(t, &m, "program")
	m.enterCopyModeForFocusedWindow()
	m.toggleQuakeTerminal()
	run(t, m.quakeTerminal)
	var state handover.App
	failed := make(chan error, 1)
	m = update(m, RestartMsg{Failed: failed, Start: func(s handover.App) error {
		state = s
		return errors.New("no such build")
	}})
	if err := <-failed; err == nil || err.Error() != "no such build" {
		t.Errorf("reported is %v", err)
	}
	if len(state.Active.Terminals) != 1 || state.Quake == nil {
		t.Errorf("the other build gets %d terminals", len(state.Active.Terminals))
	}
	for term, want := range map[*terminal.Terminal]string{m.terminals[w.ID]: "program got echo 'this'", m.quakeTerminal: "\nthis"} {
		term.SendText("echo 'this'\r")
		waitForText(t, term, want)
	}
}

func TestRestartFromMenu(t *testing.T) {
	for env, want := range map[string]string{
		"":                    "termdesk does not run in a session",
		"/somewhere/work.env": `session "work" not found`,
	} {
		t.Setenv(clientenv.PathVar, env)
		m := setupDesktop(t)
		next, cmd := m.executeMenuAction("restart")
		if cmd == nil {
			t.Fatal("nothing happens")
		}
		m = update(next.(Model), cmd())
		if text := normalizeViewText(screen(m)); !strings.Contains(text, "Restart Failed") || !strings.Contains(text, want) {
			t.Errorf("the screen does not say %q:\n%s", want, text)
		}
	}
}

func TestRestartWaitsForBusyTerminal(t *testing.T) {
	m := setupDesktop(t)
	first := openEcho(t, &m, "first")
	slow := openEcho(t, &m, "slow")
	release := make(chan struct{})
	m.terminals[slow.ID].SetOnOutput(func() { <-release })
	m.terminals[slow.ID].SendText("something\r")
	time.Sleep(50 * time.Millisecond)

	defer func(d time.Duration) { restartPause = d }(restartPause)
	restartPause = 100 * time.Millisecond
	if _, _, err := m.pauseForRestart(); err == nil || !strings.Contains(err.Error(), "slow") {
		t.Errorf("%v does not tell which program is in the way", err)
	}
	close(release)
	for id, name := range map[string]string{first.ID: "first", slow.ID: "slow"} {
		m.terminals[id].SendText("more\r")
		waitForText(t, m.terminals[id], name+" got more")
	}
}

// What is only on its way is done, or left, before the restart.
func TestRestartFinishesTransitions(t *testing.T) {
	m := setupDesktop(t)
	m.animationsOn = true
	restored := openEcho(t, &m, "restored")
	m = resizeTo(windowAction(m, "maximize"), 90, 30)
	m = windowAction(m, "restore") // to a size that the screen had room for
	copying := openEcho(t, &m, "copying")
	m.enterCopyModeForFocusedWindow()
	fits := func() bool {
		w := m.wm.WindowByID(restored.ID)
		return m.wm.WorkArea().Intersect(w.Rect) == w.Rect && m.terminals[w.ID].Width() == w.ContentRect().Width
	}
	if m.inputMode != ModeCopy || fits() {
		t.Fatal("the test does not work")
	}
	m = restarted(t, &m, nil)
	if m.inputMode != ModeTerminal || m.wm.FocusedWindow().ID != copying.ID {
		t.Errorf("window %s has the focus, in mode %v", m.wm.FocusedWindow().ID, m.inputMode)
	}
	if !fits() {
		t.Errorf("the restored window at %v does not fit on the screen", m.wm.WindowByID(restored.ID).Rect)
	}
}

// The new build reads the configuration again.
func TestRestartWithAnotherTheme(t *testing.T) {
	m := setupDesktop(t)
	w := openEcho(t, &m, "program")
	dir := config.CustomThemesDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		filepath.Join(dir, "tall.toml"):   "title_bar_height = 3\ncontent_bg = \"#123456\"\n",
		os.Getenv("TERMDESK_CONFIG_PATH"): "tour_completed = true\ntheme = \"tall\"\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	next := restarted(t, &m, nil)
	next = update(next, tea.WindowSizeMsg{Width: m.width, Height: m.height})
	area := next.wm.WindowByID(w.ID).ContentRect()
	if term := next.terminals[w.ID]; next.theme.TitleBarRows() != 3 || area.Y != w.Rect.Y+3 || term.Height() != area.Height {
		t.Errorf("the content of %v is in %v, the terminal has %d rows", w.Rect, area, term.Height())
	}
	if got := next.terminals[w.ID].BackgroundColor(); got != hexToColor("#123456") {
		t.Errorf("the background is %v", got)
	}
}

func TestNoRestartWhileStarting(t *testing.T) {
	withTestConfig(t)
	m := New()
	m.workspaceRestorePending = false // as without auto-save
	if _, _, err := m.pauseForRestart(); err == nil {
		t.Error("the size of the screen is not known yet")
	}
	m = update(New(), tea.WindowSizeMsg{Width: 120, Height: 40})
	if _, _, err := m.pauseForRestart(); err == nil {
		t.Error("the workspace is not restored yet and would be lost")
	}
}

func TestRestartOpensNothing(t *testing.T) {
	m := setupDesktop(t)
	openEcho(t, &m, "program")
	project := m.workspaceProjectDir()
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := workspace.SaveWorkspace(m.captureWorkspaceState(), project); err != nil {
		t.Fatal(err)
	}
	next := restarted(t, &m, nil)
	next.projectConfig = &config.ProjectConfig{AutoStart: []config.AutoStartItem{{Command: "/bin/cat"}}}
	for _, msg := range []tea.Msg{WorkspaceRestoreMsg{}, tea.WindowSizeMsg{Width: 100, Height: 40}} {
		next = update(next, msg)
	}
	if n := len(next.wm.Windows()); n != 1 {
		t.Errorf("%d windows are open", n)
	}
}

func TestRestartOfWallpaper(t *testing.T) {
	m := setupDesktop(t)
	m.wallpaperMode, m.wallpaperProgram = "program", "/bin/cat"
	m.launchWallpaperTerminal()
	first := m.wallpaperTerminal
	run(t, first)
	cmd, _ := m.restart(func(s handover.App) error {
		if len(s.Active.Terminals) != 0 || !first.IsClosed() {
			t.Error("the wallpaper is still there")
		}
		return errors.New("failed")
	})
	if cmd == nil {
		t.Fatal("the wallpaper does not come back")
	}
	m = update(m, cmd())
	if m.wallpaperTerminal == nil {
		t.Fatal("the wallpaper does not come back")
	}
	m.wallpaperTerminal.Close()
}

func TestCheckHandover(t *testing.T) {
	m := setupDesktop(t)
	w := openEcho(t, &m, "program")
	s, resume, err := m.pauseForRestart()
	if err != nil {
		t.Fatal(err)
	}
	s = handOver(t, s)
	if err := CheckHandover(s); err != nil {
		t.Error(err)
	}
	s.Active.Terminals["another"] = s.Active.Terminals[w.ID]
	if err := CheckHandover(s); err == nil {
		t.Error("a program would be lost, as no window shows it")
	}
	delete(s.Active.Terminals, "another")
	damaged := s.Active.Terminals[w.ID]
	damaged.Emulator.Main.Cells = nil
	s.Active.Terminals[w.ID] = damaged
	if err := CheckHandover(s); err == nil {
		t.Error("a damaged terminal is accepted")
	}
	if err := CheckHandover(handover.App{Width: math.MaxInt, Height: 1}); err == nil {
		t.Error("a desktop that cannot be drawn is accepted")
	}
	if _, err := unix.IoctlGetWinsize(s.Active.Terminals[w.ID].Fd, unix.TIOCGWINSZ); err != nil {
		t.Errorf("the check has closed the terminal: %v", err)
	}
	resume()
	m.terminals[w.ID].SendText("this\r")
	waitForText(t, m.terminals[w.ID], "program got this")
}

func TestResumedProgramsAreRead(t *testing.T) {
	m := setupDesktop(t)
	hidden := openEcho(t, &m, "hidden")
	m.backgroundWorkspaces["/other/.termdesk-workspace.toml"] = m.activeWorkspace()
	m.wm = window.NewManager(m.width, m.height)
	m.terminals = make(map[string]*terminal.Terminal)
	shown := openEcho(t, &m, "shown")
	s, _, err := m.pauseForRestart()
	if err != nil {
		t.Fatal(err)
	}
	next := NewResumed(handOver(t, s), terminal.Adopt)
	defer next.closeAllTerminals()
	p := tea.NewProgram(exitWatcher(nil), tea.WithInput(nil), tea.WithOutput(io.Discard), tea.WithoutSignals())
	go p.Run()
	defer p.Kill()
	next.SetProgram(p)
	next.Init()
	for _, bg := range next.backgroundWorkspaces {
		bg.terminals[hidden.ID].SendText("this\r")
		waitForText(t, bg.terminals[hidden.ID], "hidden got this")
	}
	next.terminals[shown.ID].SendText("this\r")
	waitForText(t, next.terminals[shown.ID], "shown got this")
}

// The new build runs on the same screen as the old one.
func TestRestartOnScreen(t *testing.T) {
	for graphics, image := range map[string]string{
		"kitty": show("red", "c=4,r=2"),
		"sixel": `printf '\033Pq"1;1;40;40#0;2;100;0;0#0!40~-!40~-!40~-!40~-!40~-!40~-!40N\033\\'; `,
	} {
		t.Run(graphics, func(t *testing.T) {
			first := newImageHost(t, graphics)
			s := first.open(2, 2, 60, 20)
			s.run(image + "echo; echo first")
			first.waitFor("the image", func() bool { return len(first.images()) > 0 })
			var state handover.App
			first.waitFor("the end of the start", func() bool {
				var err error
				first.do(func(m *Model) tea.Cmd { state, _, err = m.pauseForRestart(); return nil })
				return err == nil
			})
			second := first.replace(func() Model { return NewResumed(handOver(t, state), terminal.Adopt) })
			second.expect("after the restart")
			second.do(func(m *Model) tea.Cmd { s.term = m.terminals[s.id]; return nil })
			s.run("echo second")
			second.waitFor("the output", func() bool { return strings.Contains(second.text(2, 2, 60, 20), "second") })
			if text := second.text(2, 2, 60, 20); !strings.Contains(text, "first") {
				t.Errorf("the user sees:\n%s", text)
			}
		})
	}
}
