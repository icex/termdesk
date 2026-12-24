package app

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/icex/termdesk/internal/handover"
	"github.com/icex/termdesk/internal/logging"
	"github.com/icex/termdesk/internal/session"
	"github.com/icex/termdesk/internal/terminal"
	"github.com/icex/termdesk/internal/window"
)

// restartPause is how long the output of all programs may take to be processed
// before a restart.
var restartPause = 5 * time.Second

// requestRestart asks for the termdesk that is installed now to go on with this
// session.
func (m *Model) requestRestart() tea.Cmd {
	binary := m.exePath
	return func() tea.Msg {
		name := session.Current()
		if name == "" {
			return restartFailedMsg{errors.New("termdesk does not run in a session")}
		}
		return restartFailedMsg{session.Restart(name, binary)}
	}
}

// restart gives the desktop to start, which replaces this process by another
// build of termdesk. That returns only if it fails, and everything goes on here.
func (m *Model) restart(start func(handover.App) error) (cmd tea.Cmd, err error) {
	state, resume, err := m.pauseForRestart()
	if err == nil {
		if m.wallpaperTerminal != nil {
			m.closeWallpaperTerminal()
			cmd = tea.Tick(time.Second, func(time.Time) tea.Msg { return WallpaperRestartMsg{} })
		}
		err = start(state)
		resume()
	}
	logging.Error("restart failed: %v", err)
	return cmd, err
}

// pauseForRestart stops all terminals and returns what another build needs to go
// on with them, and a function that lets them go on here.
func (m *Model) pauseForRestart() (s handover.App, resume func(), err error) {
	if !m.ready || m.workspaceRestorePending {
		return s, nil, errors.New("termdesk is still starting")
	}
	m.leaveCopyMode()
	m.finishAnimations()

	var paused []*terminal.Terminal
	resumeAll := func() {
		for _, term := range paused {
			term.Resume()
		}
	}
	defer func() {
		if err != nil {
			resumeAll()
		}
	}()
	deadline := time.Now().Add(restartPause)
	capture := func(title string, term *terminal.Terminal) (handover.Terminal, error) {
		err := term.Pause(time.Until(deadline))
		if err == nil {
			paused = append(paused, term)
			var state handover.Terminal
			if state, err = term.CaptureState(); err == nil {
				return state, nil
			}
		}
		return handover.Terminal{}, fmt.Errorf("%s: %w", title, err)
	}
	captureWorkspace := func(path string, ws *backgroundWorkspace) (handover.Workspace, error) {
		state := handover.Workspace{Path: path, SaveBlocked: ws.saveBlocked, Terminals: make(map[string]handover.Terminal)}
		for _, w := range ws.wm.Windows() {
			for _, id := range terminalIDs(w) {
				if term := ws.terminals[id]; term != nil {
					var err error
					if state.Terminals[id], err = capture(w.Title, term); err != nil {
						return state, err
					}
				}
			}
			saved := handover.Window{Window: *w, Splits: window.EncodeSplitTree(w.SplitRoot)}
			saved.SplitRoot, saved.Content = nil, nil
			state.Windows = append(state.Windows, saved)
		}
		return state, nil
	}

	s = handover.App{
		Width: m.width, Height: m.height,
		QuakeOpen: m.quakeVisible, QuakeHeight: m.quakeHeightPct,
		TerminalMode: m.inputMode == ModeTerminal, TerminalModeAfter: m.quakeReturnMode == ModeTerminal,
		SyncPanes: m.syncPanes,
		Tiling:    m.tilingMode, TilingLayout: m.tilingLayout, TilePreset: m.tileSpawnPreset,
		TileSlots: m.minimizedTileSlots,
		Clipboard: m.clipboard.HistoryEntries(),
	}
	for _, item := range m.dock.Items {
		if item.WindowID != "" {
			s.Dock = append(s.Dock, item.WindowID)
		}
	}
	if s.Active, err = captureWorkspace(m.activeWorkspacePath, m.activeWorkspace()); err != nil {
		return s, nil, err
	}
	for path, bg := range m.backgroundWorkspaces {
		ws, err := captureWorkspace(path, bg)
		if err != nil {
			return s, nil, err
		}
		s.Background = append(s.Background, ws)
	}
	if m.quakeTerminal != nil {
		state, err := capture("Quake terminal", m.quakeTerminal)
		if err != nil {
			return s, nil, err
		}
		s.Quake = &state
	}
	return s, resumeAll, nil
}

// terminalIDs returns the IDs of the terminals in a window.
func terminalIDs(w *window.Window) []string {
	if w.IsSplit() {
		return w.SplitRoot.AllTermIDs()
	}
	return []string{w.ID}
}

// NewResumed returns a model that goes on where another build of termdesk stopped.
// open makes the terminals: terminal.Adopt, or terminal.Preview for a check.
func NewResumed(s handover.App, open func(s handover.Terminal, cellPixelW, cellPixelH int) (*terminal.Terminal, error)) Model {
	m := New()
	m.workspaceRestorePending, m.autoStartTriggered = false, true
	m.perf.resumed = true
	m.setScreenSize(s.Width, s.Height)
	m.syncPanes = s.SyncPanes
	m.menuBar.SetSyncPanesLabel(m.syncPanes)
	m.tilingMode, m.tilingLayout, m.tileSpawnPreset = s.Tiling, s.TilingLayout, s.TilePreset
	m.syncTilingMenuLabel()
	maps.Copy(m.minimizedTileSlots, s.TileSlots)
	m.clipboard.RestoreEntries(s.Clipboard)

	openWorkspace := func(ws handover.Workspace) *backgroundWorkspace {
		bg := &backgroundWorkspace{
			saveBlocked:  ws.SaveBlocked,
			wm:           window.NewManager(s.Width, s.Height),
			terminals:    make(map[string]*terminal.Terminal),
			paneRedirect: make(map[string]string),
		}
		windows := make([]*window.Window, len(ws.Windows))
		for i := range ws.Windows {
			w := &ws.Windows[i].Window
			windows[i] = w
			w.SplitRoot = window.DecodeSplitTree(ws.Windows[i].Splits)
			w.TitleBarHeight = m.theme.TitleBarRows()
			for _, id := range terminalIDs(w) {
				state, ok := ws.Terminals[id]
				if !ok {
					continue // its program could not be started
				}
				term, err := open(state, m.cellPixelW, m.cellPixelH)
				if err != nil {
					logging.Error("cannot go on with the terminal of %q: %v", w.Title, err)
					bg.closed = append(bg.closed, PtyClosedMsg{WindowID: id, Err: err})
					continue
				}
				term.SetDefaultColors(m.windowContentDefaults(w))
				bg.terminals[id] = term
			}
		}
		bg.wm.SetWindows(windows)
		return bg
	}
	for i := range s.Active.Windows {
		if w := &s.Active.Windows[i]; w.Order == 0 { // from a build that only knows s.Dock
			w.Order = slices.Index(s.Dock, w.ID) + 1
		}
	}
	active := openWorkspace(s.Active)
	m.wm, m.terminals = active.wm, active.terminals
	m.activeWorkspacePath, m.workspaceSaveBlocked = s.Active.Path, s.Active.SaveBlocked
	m.updateWorkspaceWidget(m.workspaceProjectDir())
	for _, ws := range s.Background {
		m.backgroundWorkspaces[ws.Path] = openWorkspace(ws)
	}

	m.quakeHeightPct = quakeHeightPctOrDefault(s.QuakeHeight)
	if s.TerminalMode {
		m.inputMode = ModeTerminal
	}
	if s.TerminalModeAfter {
		m.quakeReturnMode = ModeTerminal
	}
	if s.Quake != nil {
		if term, err := open(*s.Quake, m.cellPixelW, m.cellPixelH); err != nil {
			logging.Error("cannot go on with the quake terminal: %v", err)
			active.closed = append(active.closed, PtyClosedMsg{WindowID: quakeTermID, Err: err})
		} else {
			c := m.theme.C()
			term.SetDefaultColors(c.DefaultFg, c.ContentBg)
			m.quakeTerminal = term
			m.terminals[quakeTermID] = term
		}
		if m.quakeVisible = s.QuakeOpen; m.quakeVisible {
			m.quakeTargetH = float64(m.quakeFullHeight())
			m.quakeAnimH = m.quakeTargetH
		}
	}
	m.updateDockReserved()
	m.updateDockRunning()
	for _, msg := range active.closed {
		next, _ := m.handleUpdate(msg)
		m = next.(Model)
	}
	return m
}

// CheckHandover tells whether this build can go on with the desktop of another
// one. It leaves the programs alone.
func CheckHandover(s handover.App) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("cannot go on with the desktop: %v", r)
		}
	}()
	left := len(s.Active.Terminals)
	for _, ws := range s.Background {
		left += len(ws.Terminals)
	}
	if s.Quake != nil {
		left++
	}
	m := NewResumed(s, func(state handover.Terminal, cellPixelW, cellPixelH int) (*terminal.Terminal, error) {
		left--
		term, failure := terminal.Preview(state, cellPixelW, cellPixelH)
		if err == nil {
			err = failure
		}
		return term, failure
	})
	defer m.closeAllTerminals()
	m.View()
	if err == nil && left != 0 {
		err = errors.New("the desktop has terminals without a window")
	}
	return err
}
