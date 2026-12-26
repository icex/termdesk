package app

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/icex/termdesk/internal/config"
	"github.com/icex/termdesk/internal/logging"
	"github.com/icex/termdesk/internal/notification"
	"github.com/icex/termdesk/internal/terminal"
	"github.com/icex/termdesk/internal/window"
	"github.com/icex/termdesk/internal/workspace"
	"github.com/icex/termdesk/pkg/geometry"
)

const envHomeDir = "TERMDESK_HOME"

func appHomeDir() string {
	if override := strings.TrimSpace(os.Getenv(envHomeDir)); override != "" {
		return override
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return home
}

// isAppStateCapable returns true if the command supports SIGUSR1/OSC 667.
// Only termdesk-* apps implement this protocol. Sending SIGUSR1 to a regular
// shell (bash/zsh) would kill it since the default action is termination.
func isAppStateCapable(command string) bool {
	base := filepath.Base(command)
	return strings.HasPrefix(base, "termdesk-")
}

// isVimEditor returns true if the command is nvim or vim.
func isVimEditor(command string) bool {
	base := filepath.Base(command)
	return base == "nvim" || base == "vim"
}

// vimSessionsDir returns the directory for vim session files.
func vimSessionsDir() string {
	home := appHomeDir()
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".config", "termdesk", "sessions")
}

// vimSessionPath returns the session file path for a given window ID.
func vimSessionPath(windowID string) string {
	dir := vimSessionsDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, fmt.Sprintf("vim-%s.vim", windowID))
}

// signalAppsForCapture sends SIGUSR1/OSC 667 signals to cooperating apps
// to prepare apps for workspace state capture. This is fast (no blocking).
// Call this before captureWorkspaceState() — for auto-save, responses from
// the previous cycle's signals are already available.
func (m *Model) signalAppsForCapture() {
	// Workspace capture must not send editor keystrokes or write user documents.
	// Editors keep their own swap/undo recovery; only cooperating bundled apps
	// are asked for state through SIGUSR1.
	// Request app state from terminals that support the protocol.
	for _, w := range m.wm.Windows() {
		if isAppStateCapable(w.Command) {
			if term, ok := m.terminals[w.ID]; ok {
				_ = term.RequestAppState()
			}
		}
	}
}

// captureWorkspaceState creates a WorkspaceState from current Model state.
// Does NOT block — call signalAppsForCapture() ahead of time (or rely on
// previous auto-save cycle's signals) to ensure vim/app state is fresh.
func (m *Model) captureWorkspaceState() workspace.WorkspaceState {
	focusedWin := m.wm.FocusedWindow()
	focusedID := ""
	if focusedWin != nil {
		focusedID = focusedWin.ID
	}
	state := workspace.WorkspaceState{
		FocusedID:   focusedID,
		CapturedAt:  time.Now(),
		SaveBlocked: m.workspaceSaveBlocked,
	}

	// Build a map of foreground commands per terminal (for detecting nvim in shells).
	type fgInfo struct {
		command string // foreground process name (e.g. "nvim")
		isVim   bool
	}
	fgCommands := make(map[string]fgInfo)
	for termID, term := range m.terminals {
		cmd := term.ForegroundCommand()
		fgCommands[termID] = fgInfo{command: cmd, isVim: isVimEditor(cmd)}
	}

	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/sh"
	}

	// captureTermState captures command, workdir, and buffer for a single terminal.
	captureTermState := func(termID string, w *window.Window) (cmd string, args []string, workDir, bufContent string, bufRows, bufCols int) {
		cmd, args = w.Command, w.Args
		if w.IsSplit() && termID != w.ID {
			cmd, args = "", nil // only the first pane runs the window's command
		}
		if cmd == "" {
			cmd = shell
		}

		// If foreground process is vim/nvim but stored command is a shell,
		// override to launch vim directly on restore (with session file).
		fg := fgCommands[termID]
		if fg.isVim && !isVimEditor(cmd) {
			cmd = fg.command
			args = nil
		}

		workDir = w.WorkDir
		if term, ok := m.terminals[termID]; ok {
			if liveCWD := term.GetCWD(); liveCWD != "" {
				workDir = liveCWD
			}
			bufContent = term.CaptureFullBuffer(1000)
			bufRows = term.Height()
			bufCols = term.Width()
		}
		return
	}

	// Capture windows (skip exited — quake terminal is standalone, not a window)
	for _, w := range m.wm.Windows() {
		if w.Exited {
			continue
		}

		cmd, args, workDir, bufContent, bufRows, bufCols := captureTermState(w.ID, w)

		ws := workspace.WindowState{
			ID:            w.ID,
			Title:         w.Title,
			DefaultTitle:  w.DefaultTitle,
			TitleLocked:   w.TitleLocked,
			Command:       cmd,
			Args:          args,
			WorkDir:       workDir,
			X:             w.Rect.X,
			Y:             w.Rect.Y,
			Width:         max(w.Rect.Width, w.FullWidth),
			Height:        max(w.Rect.Height, w.FullHeight),
			ZIndex:        w.ZIndex,
			Order:         w.Order,
			Minimized:     w.Minimized,
			Resizable:     w.Resizable,
			AutoMaximized: w.AutoMaximized,
			Snap:          w.Snap.String(),
			ThemeOverride: w.ThemeOverride,
		}

		if w.PreMaxRect != nil {
			ws.PreMaxRect = &geometry.Rect{
				X:      w.PreMaxRect.X,
				Y:      w.PreMaxRect.Y,
				Width:  w.PreMaxRect.Width,
				Height: w.PreMaxRect.Height,
			}
		}

		if w.IsSplit() {
			// Capture split layout and per-pane terminal data
			ws.SplitTree = window.EncodeSplitTree(w.SplitRoot)
			ws.FocusedPane = w.FocusedPane
			paneIDs := w.SplitRoot.AllTermIDs()
			for _, paneID := range paneIDs {
				pCmd, pArgs, pWorkDir, pBufContent, pBufRows, pBufCols := captureTermState(paneID, w)
				ws.Panes = append(ws.Panes, workspace.PaneState{
					TermID:        paneID,
					Command:       pCmd,
					Args:          pArgs,
					WorkDir:       pWorkDir,
					BufferContent: pBufContent,
					BufferRows:    pBufRows,
					BufferCols:    pBufCols,
				})
				if pBufContent != "" {
					ws.Panes[len(ws.Panes)-1].BufferFile = paneID
				}
			}
		} else {
			// Single terminal — capture buffer and app state
			if term, ok := m.terminals[w.ID]; ok {
				ws.BufferContent = bufContent
				if bufContent != "" {
					ws.BufferFile = w.ID
				}
				ws.BufferRows = bufRows
				ws.BufferCols = bufCols
				if appState := term.AppState(); appState != "" {
					ws.AppStateData = appState
				}
			}
		}

		state.Windows = append(state.Windows, ws)
	}

	// Capture clipboard history (limit item length to avoid huge files)
	if m.clipboard != nil {
		rawHistory := m.clipboard.GetHistory()
		for _, item := range rawHistory {
			// Limit each clipboard item to 1000 bytes, without half a character
			if cut := 1000; len(item) > cut {
				for cut > 1000-utf8.UTFMax && !utf8.RuneStart(item[cut]) {
					cut--
				}
				item = item[:cut] + "... [truncated]"
			}
			state.Clipboard = append(state.Clipboard, item)
		}
	}

	// Note: We don't save notifications - they're transient UI state

	// Buffers are shared by saved and background workspaces. Never sweep the
	// global store using only the active workspace's IDs.

	return state
}

// updateWorkspaceWidget sets the workspace widget name from the given directory.
func (m *Model) updateWorkspaceWidget(dir string) {
	if m.workspaceWidget == nil {
		return
	}
	if dir == "" {
		m.workspaceWidget.DisplayName = "Default"
		return
	}
	m.workspaceWidget.DisplayName = filepath.Base(dir)
}

// restoreWorkspace restores windows and state from saved WorkspaceState.
// If projectDir is non-empty, changes the working directory to that path.
func (m *Model) restoreWorkspace(state *workspace.WorkspaceState, projectDir string) bool {
	if state.SourcePath != "" && !state.Trusted {
		m.workspaceSaveBlocked = true
		m.notifications.Push("Workspace Needs Trust", "Inspect its commands, then run: termdesk trust "+state.SourcePath, notification.Warning)
		return false
	}

	m.workspaceSaveBlocked = false
	m.updateWorkspaceWidget(projectDir)

	// Change to workspace directory if specified
	if projectDir != "" {
		if err := os.Chdir(projectDir); err != nil {
			dbg("Failed to chdir to workspace directory %s: %v", projectDir, err)
		} else {
			dbg("Changed directory to workspace: %s", projectDir)
		}
	}

	// Restore windows, after those that are open already
	last := m.wm.LastOrder()
	for _, ws := range state.Windows {
		// Create window
		rect := geometry.Rect{
			X:      ws.X,
			Y:      ws.Y,
			Width:  ws.Width,
			Height: ws.Height,
		}

		win := window.NewWindow(ws.ID, ws.Title, rect, nil)
		win.DefaultTitle = cmp.Or(ws.DefaultTitle, ws.Title)
		win.TitleLocked = ws.TitleLocked
		win.Command = ws.Command
		win.Args = ws.Args
		win.WorkDir = ws.WorkDir
		win.ZIndex = ws.ZIndex
		if ws.Order > 0 {
			win.Order = last + ws.Order
		}
		win.Minimized = ws.Minimized
		win.Resizable = ws.Resizable
		win.Snap = window.ParseSnapEdge(ws.Snap)
		win.TitleBarHeight = m.theme.TitleBarRows()
		win.Icon, win.IconColor = m.windowIcon(ws.Command)
		win.ThemeOverride = ws.ThemeOverride
		if ws.PreMaxRect != nil {
			win.PreMaxRect = &geometry.Rect{
				X:      ws.PreMaxRect.X,
				Y:      ws.PreMaxRect.Y,
				Width:  ws.PreMaxRect.Width,
				Height: ws.PreMaxRect.Height,
			}
			win.AutoMaximized = ws.AutoMaximized
		}
		win.Enlarge() // no program starts without any space

		m.wm.AddWindow(win)
		shell := os.Getenv("SHELL")
		if shell == "" {
			shell = "/bin/sh"
		}

		if ws.SplitTree != "" && len(ws.Panes) > 0 {
			// Restore split window: reconstruct tree and create per-pane terminals
			win.SplitRoot = window.DecodeSplitTree(ws.SplitTree)
			win.FocusedPane = ws.FocusedPane
			if win.SplitRoot == nil {
				continue // corrupted tree — skip
			}
			// In a small window some panes are not in the layout. Their programs
			// need a size, too.
			cr := win.SplitContentRect()
			minWidth, minHeight := win.SplitRoot.MinSize()
			cr.Width, cr.Height = max(cr.Width, minWidth), max(cr.Height, minHeight)
			panes := win.SplitRoot.Layout(cr)

			// Build lookup for pane data by term ID
			paneData := make(map[string]*workspace.PaneState, len(ws.Panes))
			for i := range ws.Panes {
				paneData[ws.Panes[i].TermID] = &ws.Panes[i]
			}

			for _, pr := range panes {
				pd := paneData[pr.TermID]
				if pd == nil {
					continue
				}
				pCmd, pArgs := pd.Command, pd.Args
				if pr.TermID == ws.ID {
					pCmd, pArgs = ws.Command, ws.Args
				}
				if pCmd == "" {
					pCmd = shell
				}
				pWorkDir := pd.WorkDir
				if pWorkDir == "" {
					pWorkDir = ws.WorkDir
				}

				graphicsEnv := m.graphicsEnv(pr.TermID)

				paneTerm, pErr := terminal.New(pCmd, pArgs, pr.Rect.Width, pr.Rect.Height,
					m.cellPixelW, m.cellPixelH, pWorkDir, graphicsEnv...)
				if pErr != nil && pr.TermID != ws.ID {
					// Older versions saved the name of the process that was running in
					// the shell of the pane, such as "npm run dev".
					paneTerm, pErr = terminal.NewShell(pr.Rect.Width, pr.Rect.Height,
						m.cellPixelW, m.cellPixelH, pWorkDir, graphicsEnv...)
				}
				if pErr != nil {
					continue
				}
				pfg, pbg := m.windowContentDefaults(win)
				paneTerm.SetDefaultColors(pfg, pbg)
				m.terminals[pr.TermID] = paneTerm
				m.termCreatedAt[pr.TermID] = time.Now()

				// Restore buffer
				if pd.BufferFile != "" {
					if bufContent := workspace.LoadBuffer(pd.BufferFile); bufContent != "" {
						m.windowBuffers[pr.TermID] = bufContent
						paneTerm.RestoreBuffer(bufContent)
					}
				}
				m.spawnPTYReader(pr.TermID, paneTerm)
			}
		} else {
			// Restore single terminal window
			contentW := win.Rect.Width - 2
			contentH := win.Rect.Height - win.TitleBarHeight - 1

			var term *terminal.Terminal
			var err error
			// Pass app state via env var if available (SIGUSR1/OSC 667 protocol)
			var extraEnv []string
			if ws.AppStateData != "" {
				extraEnv = append(extraEnv, "TERMDESK_APP_STATE="+ws.AppStateData)
			}

			if ws.Command == "" || ws.Command == shell {
				term, err = terminal.NewShell(contentW, contentH, m.cellPixelW, m.cellPixelH, ws.WorkDir, extraEnv...)
			} else {
				term, err = terminal.New(ws.Command, ws.Args, contentW, contentH, m.cellPixelW, m.cellPixelH, ws.WorkDir, extraEnv...)
			}

			if err == nil && term != nil {
				wfg, wbg := m.windowContentDefaults(win)
				term.SetDefaultColors(wfg, wbg)
				m.terminals[ws.ID] = term
				m.termCreatedAt[ws.ID] = time.Now()

				// Restore buffer content from external file to emulator (visual continuity).
				if ws.BufferFile != "" {
					if bufContent := workspace.LoadBuffer(ws.BufferFile); bufContent != "" {
						m.windowBuffers[ws.ID] = bufContent
						term.RestoreBuffer(bufContent)
					}
				}

				m.spawnPTYReader(ws.ID, term)

				// For vim/nvim: restore session via delayed :source command.
				if isVimEditor(ws.Command) {
					sessPath := vimSessionPath(ws.ID)
					if sessPath != "" {
						if _, err := os.Stat(sessPath); err == nil {
							t := term // capture for goroutine
							go func() {
								time.Sleep(500 * time.Millisecond)
								t.WriteInput([]byte("\x1b:source " + sessPath + "\r"))
							}()
						}
					}
				}
			}
		}
	}

	// Restore focused window — prefer a non-minimized window.
	// Terminal mode must never be active on a minimized window.
	if state.FocusedID != "" {
		m.wm.FocusWindow(state.FocusedID)
	}
	if fw := m.wm.FocusedWindow(); fw != nil && fw.Minimized {
		m.wm.FocusNextVisible()
	}
	m.syncFocusInputMode()
	if m.width > 0 && m.height > 0 {
		m.fitWindows()
	}

	// Restore clipboard
	if m.clipboard != nil && len(state.Clipboard) > 0 {
		m.clipboard.RestoreHistory(state.Clipboard)
	}

	// Note: We don't restore notifications - they're transient UI state, not part of the workspace
	// nextTerminalNumber() dynamically computes the next available number from window titles.
	return true
}

// switchToProject switches to a different project workspace.
func (m *Model) switchToProject(projectPath string) tea.Cmd {
	// Save current workspace to project-specific file
	currentProjectDir := m.workspaceProjectDir()
	state := m.captureWorkspaceState()
	go func() {
		if err := workspace.SaveWorkspace(state, currentProjectDir); err != nil {
			logging.Error("workspace save failed: %v", err)
		}
	}()

	// Release cached render buffers before switching workspace
	for id, entry := range m.windowCache {
		if entry != nil && entry.buf != nil {
			ReleaseBuffer(entry.buf)
		}
		delete(m.windowCache, id)
	}

	// Close all windows and terminals
	for id := range m.terminals {
		if term, ok := m.terminals[id]; ok {
			term.Close()
		}
		delete(m.terminals, id)
	}
	m.wm = window.NewManager(m.width, m.height)
	m.wm.SetBounds(m.width, m.height)
	m.wm.SetReserved(1, 1)

	// Load new project config
	newConfig, _ := config.FindProjectConfig(projectPath)
	m.projectConfig = newConfig
	m.autoStartTriggered = false

	// Load workspace from new project
	if ws, err := workspace.LoadWorkspace(projectPath); err == nil && ws != nil {
		m.restoreWorkspace(ws, projectPath)
	}
	m.updateDockReserved()

	// Trigger auto-start for new project
	if m.projectConfig != nil && len(m.projectConfig.AutoStart) > 0 {
		m.autoStartTriggered = true
		return m.runProjectAutoStart()
	}

	return nil
}

// saveWorkspaceNow manually saves the current workspace immediately.
// Signals apps and captures state non-blocking — relies on auto-save
// having already sent signals in a previous cycle.
func (m *Model) saveWorkspaceNow() {
	if m.workspaceSaveBlocked {
		m.notifications.Push("Save Blocked", "Trust and reopen the saved workspace before saving over it.", notification.Warning)
		return
	}

	projectDir := m.workspaceProjectDir()

	m.signalAppsForCapture()
	state := m.captureWorkspaceState()
	wsName := "Global Workspace"
	if projectDir != "" {
		wsName = filepath.Base(projectDir)
	}
	m.notifications.Push("Workspace Saved", fmt.Sprintf("Saved workspace: %s", wsName), notification.Info)
	m.lastWorkspaceSave = time.Now()
	go func() {
		if err := workspace.SaveWorkspace(state, projectDir); err != nil {
			logging.Error("workspace save failed: %v", err)
		}
	}()
}

// toggleWorkspacePicker shows/hides the workspace picker.
// Discovery runs asynchronously via tea.Cmd to avoid blocking the event loop.
func (m *Model) toggleWorkspacePicker() tea.Cmd {
	m.workspacePickerVisible = !m.workspacePickerVisible
	if m.workspacePickerVisible {
		m.workspacePickerSelected = 0
		m.workspaceList = nil
		m.workspaceWindowCounts = nil
		// Run discovery in background goroutine
		return func() tea.Msg {
			paths := discoverWorkspaces()
			counts := make([]int, len(paths))
			for i, wsPath := range paths {
				dir := filepath.Dir(wsPath)
				if ws, err := workspace.LoadWorkspace(dir); err == nil && ws != nil {
					counts[i] = len(ws.Windows)
				}
			}
			return WorkspaceDiscoveryMsg{Workspaces: paths, WindowCounts: counts}
		}
	}
	return nil
}

// loadSelectedWorkspace loads the workspace selected in the picker.
func (m *Model) loadSelectedWorkspace() tea.Cmd {
	if m.workspacePickerSelected < 0 || m.workspacePickerSelected >= len(m.workspaceList) {
		return nil
	}
	return m.switchToWorkspace(m.workspaceList[m.workspacePickerSelected])
}

// stashCurrentWorkspace saves the current workspace state to disk and stashes
// the window manager + terminals in backgroundWorkspaces so processes stay alive.
func (m *Model) stashCurrentWorkspace() {
	if m.inputMode == ModeCopy || m.copySnapshot != nil {
		m.exitCopyMode()
	}
	m.finishAnimations() // terminals get the size of their windows at the end of them
	currentProjectDir := m.workspaceProjectDir()

	// Save workspace state to disk
	state := m.captureWorkspaceState()
	go func() {
		if err := workspace.SaveWorkspace(state, currentProjectDir); err != nil {
			logging.Error("workspace save failed: %v", err)
		}
	}()

	// Release cached render buffers before stashing workspace
	for id, entry := range m.windowCache {
		if entry != nil && entry.buf != nil {
			ReleaseBuffer(entry.buf)
		}
		delete(m.windowCache, id)
	}

	// Stash WM + terminals in background (processes stay alive)
	wsPath := m.activeWorkspacePath
	if wsPath != "" {
		m.backgroundWorkspaces[wsPath] = m.activeWorkspace()
	} else {
		// No active path means global workspace — close terminals
		for _, term := range m.terminals {
			term.Close()
		}
	}
}

// setTerminals makes those of another workspace the active ones. The quake terminal and the
// wallpaper belong to all workspaces, so they come along.
func (m *Model) setTerminals(terminals map[string]*terminal.Terminal) {
	for _, id := range []string{quakeTermID, wallpaperTermID} {
		if term := m.terminals[id]; term != nil {
			delete(m.terminals, id)
			terminals[id] = term
		}
	}
	m.terminals = terminals
}

func (m *Model) activeWorkspace() *backgroundWorkspace {
	return &backgroundWorkspace{
		wm:           m.wm,
		saveBlocked:  m.workspaceSaveBlocked,
		terminals:    m.terminals,
		paneRedirect: m.paneRedirect,
	}
}

// backgroundWorkspaceOf returns the background workspace that a terminal runs in,
// or nil. IDs do not tell: a copied workspace file has the same ones.
func (m *Model) backgroundWorkspaceOf(term *terminal.Terminal) *backgroundWorkspace {
	if term == nil {
		return nil
	}
	for _, bg := range m.backgroundWorkspaces {
		for _, t := range bg.terminals {
			if t == term {
				return bg
			}
		}
	}
	return nil
}

// switchToWorkspace handles the full workspace switch:
// 1. Stash current workspace (keep processes alive)
// 2. Restore from background if already opened, else load from disk
func (m *Model) switchToWorkspace(workspacePath string) tea.Cmd {
	projectDir := workspace.ProjectDirFromPath(workspacePath)
	wsName := "Global Workspace"
	if projectDir != "" {
		wsName = filepath.Base(projectDir)
	}

	// Don't switch to the same workspace, unless its file could not be loaded
	if workspacePath == m.activeWorkspacePath && !m.workspaceSaveBlocked {
		m.notifications.Push("Already Active", fmt.Sprintf("%s is already the active workspace", wsName), notification.Info)
		return nil
	}

	// Stash current workspace
	m.stashCurrentWorkspace()

	// Change to workspace directory so new terminals get the right CWD
	if projectDir != "" {
		if err := os.Chdir(projectDir); err != nil {
			dbg("switchToWorkspace: failed to chdir to %s: %v", projectDir, err)
		}

	}
	var cmd tea.Cmd
	// Check if target workspace is already in background (previously opened)
	bg, resumed := m.backgroundWorkspaces[workspacePath]
	if resumed {
		// Restore from background — processes are still alive
		delete(m.backgroundWorkspaces, workspacePath)
		m.wm = bg.wm
		m.setTerminals(bg.terminals)
		m.paneRedirect = bg.paneRedirect
		for _, msg := range bg.closed {
			cmd = appendCmd(cmd, func() tea.Msg { return msg })
		}
		m.wm.SetBounds(m.width, m.height)
		m.updateDockReserved()
		m.fitWindows()
	} else {
		m.wm = window.NewManager(m.width, m.height)
		m.wm.SetBounds(m.width, m.height)
		m.wm.SetReserved(1, 1)
		m.setTerminals(make(map[string]*terminal.Terminal))
		m.paneRedirect = make(map[string]string)
	}
	m.activeWorkspacePath = workspacePath
	m.workspaceSaveBlocked = false

	if resumed && !bg.saveBlocked {
		m.notifications.Push("Workspace Resumed", fmt.Sprintf("Resumed: %s (%d window(s))", wsName, len(m.wm.Windows())), notification.Info)
		recordWorkspaceAccess(workspacePath)
	} else {
		// Load from disk. A file that failed before may be repaired or approved now.
		if ws, err := workspace.LoadWorkspace(projectDir); err == nil && ws != nil {
			if m.restoreWorkspace(ws, projectDir) {
				m.notifications.Push("Workspace Loaded", fmt.Sprintf("Loaded: %s (%d window(s))", wsName, len(ws.Windows)), notification.Info)
				recordWorkspaceAccess(workspacePath)
			}
		} else if err != nil {
			m.blockUnreadableWorkspace(workspacePath, err)
		}
	}

	m.updateDockReserved()
	m.syncFocusInputMode()

	// Update project config if this directory has one
	newConfig, _ := config.FindProjectConfig(projectDir)
	m.projectConfig = newConfig
	m.autoStartTriggered = false

	// Update workspace widget
	if m.workspaceWidget != nil {
		m.workspaceWidget.DisplayName = wsName
	}

	// Trigger auto-start for the project (dedup skips already-running commands)
	if m.projectConfig != nil && len(m.projectConfig.AutoStart) > 0 {
		m.autoStartTriggered = true
		return appendCmd(cmd, m.runProjectAutoStart())
	}

	return cmd
}

// recordWorkspaceAccess adds a workspace to the access history in user config.
func recordWorkspaceAccess(workspacePath string) {
	err := config.UpdateUserConfig(func(cfg *config.UserConfig) {

		// Remove existing entry for this path
		var filtered []config.WorkspaceHistoryEntry
		for _, entry := range cfg.RecentWorkspaces {
			if entry.Path != workspacePath {
				filtered = append(filtered, entry)
			}
		}

		// Prepend new entry at the top
		newEntry := config.WorkspaceHistoryEntry{
			Path:       workspacePath,
			LastAccess: time.Now(),
		}
		cfg.RecentWorkspaces = append([]config.WorkspaceHistoryEntry{newEntry}, filtered...)

		// Cap at 20 workspaces
		if len(cfg.RecentWorkspaces) > 20 {
			cfg.RecentWorkspaces = cfg.RecentWorkspaces[:20]
		}

	})
	if err != nil {
		logging.Error("config save failed: %v", err)
	}
}

// loadWorkspaceFromHistory loads a workspace from the history picker selection.
func (m *Model) loadWorkspaceFromHistory(workspacePath string) tea.Cmd {
	return m.switchToWorkspace(workspacePath)
}

// loadRecentWorkspace loads a workspace by index from recent history (0-based).
func (m *Model) loadRecentWorkspace(index int) tea.Cmd {
	cfg := config.LoadUserConfig()
	if index < 0 || index >= len(cfg.RecentWorkspaces) {
		m.notifications.Push(
			"Workspace Shortcut",
			fmt.Sprintf("No workspace bound to slot %d", index+1),
			notification.Info,
		)
		return nil
	}
	return m.loadWorkspaceFromHistory(cfg.RecentWorkspaces[index].Path)
}

// createNewWorkspace creates a new blank workspace at the specified location.
// Saves the current workspace first, then closes all windows before switching.
func (m *Model) createNewWorkspace(name, path string) {
	// Ensure path is absolute
	absPath, err := filepath.Abs(path)
	if err != nil {
		m.notifications.Push("Invalid Path", fmt.Sprintf("Could not resolve path: %s", err.Error()), notification.Error)
		return
	}
	// The active workspace may not have been saved to its file yet
	if workspace.GetWorkspacePath(absPath) == m.activeWorkspacePath {
		m.notifications.Push("Already Active", fmt.Sprintf("%s is already the active workspace", filepath.Base(absPath)), notification.Info)
		return
	}

	// Create directory if it doesn't exist
	if err := os.MkdirAll(absPath, 0755); err != nil {
		m.notifications.Push("Create Failed", fmt.Sprintf("Could not create directory: %s", err.Error()), notification.Error)
		return
	}

	// Create blank workspace state
	blankState := workspace.WorkspaceState{
		Version:   1,
		SavedAt:   time.Now(),
		Windows:   []workspace.WindowState{},
		FocusedID: "",
		Clipboard: []string{},
	}

	// Save workspace file
	if err := workspace.SaveWorkspace(blankState, absPath); err != nil {
		m.notifications.Push("Save Failed", fmt.Sprintf("Could not save workspace: %s", err.Error()), notification.Error)
		return
	}

	// Optionally create a .termdesk.toml project config file with the name
	projectConfigPath := filepath.Join(absPath, ".termdesk.toml")
	if _, err := os.Stat(projectConfigPath); os.IsNotExist(err) {
		configContent := fmt.Sprintf("# Termdesk project configuration\n# Project: %s\n\n# Uncomment to add auto-start commands:\n# [[autostart]]\n# command = \"your-command\"\n# args = []\n# directory = \".\"\n# title = \"Window Title\"\n", name)
		os.WriteFile(projectConfigPath, []byte(configContent), 0644)
	}

	// Save old workspace and close all existing windows before switching.
	// Without this, old windows persist and get auto-saved onto the new workspace.
	m.stashCurrentWorkspace()
	m.wm = window.NewManager(m.width, m.height)
	m.wm.SetBounds(m.width, m.height)
	m.wm.SetReserved(1, 1)
	m.setTerminals(make(map[string]*terminal.Terminal))
	m.paneRedirect = make(map[string]string)
	m.syncFocusInputMode()

	// Switch to new workspace directory
	if err := os.Chdir(absPath); err != nil {
		dbg("createNewWorkspace: failed to chdir to %s: %v", absPath, err)
	}

	m.workspaceSaveBlocked = false
	m.activeWorkspacePath = workspace.GetWorkspacePath(absPath)
	m.updateDockReserved()

	// Update project config
	newConfig, _ := config.FindProjectConfig(absPath)
	m.projectConfig = newConfig
	m.autoStartTriggered = false

	m.updateWorkspaceWidget(absPath)
	recordWorkspaceAccess(m.activeWorkspacePath)
	m.notifications.Push("Workspace Created", fmt.Sprintf("Created new workspace: %s", name), notification.Info)
}

// discoverWorkspaces finds all .termdesk-workspace.toml files starting from home directory.
func discoverWorkspaces() []string {
	var workspaces []string

	home := appHomeDir()
	if home == "" {
		return workspaces
	}

	// Add global workspace
	globalPath := filepath.Join(home, ".config", "termdesk", "workspace.toml")
	if _, err := os.Stat(globalPath); err == nil {
		workspaces = append(workspaces, globalPath)
	}

	// Search for project workspaces in common directories.
	// On case-insensitive filesystems (macOS), "Projects" and "projects"
	// resolve to the same dir — deduplicate search dirs by real path.
	searchDirs := []string{
		filepath.Join(home, "Projects"),
		filepath.Join(home, "projects"),
		filepath.Join(home, "Sites"),
		filepath.Join(home, "sites"),
		filepath.Join(home, "Code"),
		filepath.Join(home, "code"),
		filepath.Join(home, "Dev"),
		filepath.Join(home, "dev"),
		filepath.Join(home, "src"),
		filepath.Join(home, "workspace"),
		filepath.Join(home, "git"),
	}

	// Deduplicate search dirs and results by device+inode.
	// On macOS (case-insensitive FS), "Sites" and "sites" are the same
	// directory but resolve to different strings — inode comparison is reliable.
	seenDirs := make(map[string]bool)
	seenResults := make(map[string]bool)

	fileKey := func(fi os.FileInfo) string {
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			return fmt.Sprintf("%d:%d", st.Dev, st.Ino)
		}
		return ""
	}

	// Heavy directories that can never contain workspace files
	skipDirs := map[string]bool{
		"node_modules": true, "vendor": true, "target": true,
		"build": true, "dist": true, "__pycache__": true,
		".cache": true, ".npm": true, ".cargo": true,
	}

	for _, dir := range searchDirs {
		fi, err := os.Stat(dir)
		if err != nil {
			continue
		}
		key := fileKey(fi)
		if key == "" || seenDirs[key] {
			continue
		}
		seenDirs[key] = true
		filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return filepath.SkipDir
			}
			if info.IsDir() {
				name := info.Name()
				// Skip hidden directories
				if strings.HasPrefix(name, ".") {
					return filepath.SkipDir
				}
				// Skip known heavy directories
				if skipDirs[name] {
					return filepath.SkipDir
				}
			}
			// Limit depth to avoid scanning too deep
			relPath, _ := filepath.Rel(dir, path)
			depth := strings.Count(relPath, string(filepath.Separator))
			if depth > 3 {
				return filepath.SkipDir
			}
			if !info.IsDir() && info.Name() == ".termdesk-workspace.toml" {
				rk := fileKey(info)
				if rk == "" || !seenResults[rk] {
					if rk != "" {
						seenResults[rk] = true
					}
					workspaces = append(workspaces, path)
				}
				// Project root found — skip remaining entries in this
				// directory (subdirectories). Projects don't nest, so
				// there's nothing useful deeper inside.
				// .termdesk-workspace.toml sorts before most dir names
				// (starts with '.'), so Walk hasn't entered subdirs yet.
				return filepath.SkipDir
			}
			return nil
		})
	}

	return workspaces
}

// renderWorkspacePicker draws the workspace picker overlay.
func (m *Model) renderWorkspacePicker(buf *Buffer) {
	workspaces := m.workspaceList

	if len(workspaces) == 0 {
		return
	}

	// Calculate dimensions (centered overlay)
	maxWidth := 70
	if m.width < maxWidth {
		maxWidth = m.width - 4
	}
	maxHeight := len(workspaces) + 4
	if maxHeight > m.height-4 {
		maxHeight = m.height - 4
	}

	x := (m.width - maxWidth) / 2
	y := (m.height - maxHeight) / 2

	// Parse theme colors
	bgColor := hexToColor(m.theme.ActiveBorderBg)
	fgColor := hexToColor(m.theme.MenuBarFg)
	borderColor := hexToColor(m.theme.ActiveBorderFg)
	subtleColor := hexToColor(m.theme.SubtleFg)

	// Draw semi-transparent backdrop
	for dy := 0; dy < maxHeight; dy++ {
		for dx := 0; dx < maxWidth; dx++ {
			buf.SetCell(x+dx, y+dy, ' ', fgColor, bgColor, 0)
		}
	}

	// Title
	title := " Load Workspace "
	titleX := x + (maxWidth-len(title))/2
	for i, ch := range title {
		buf.SetCell(titleX+i, y, ch, fgColor, bgColor, 0)
	}

	// Draw border
	for dx := 0; dx < maxWidth; dx++ {
		buf.SetCell(x+dx, y+1, '\u2500', borderColor, bgColor, 0)
	}

	// Workspace list
	displayCount := maxHeight - 4
	if displayCount > len(workspaces) {
		displayCount = len(workspaces)
	}

	for i := 0; i < displayCount; i++ {
		wsPath := workspaces[i]
		// Extract meaningful name from path
		var displayName string
		if strings.Contains(wsPath, ".config/termdesk") {
			displayName = "Global Workspace"
		} else {
			dir := filepath.Dir(wsPath)
			displayName = filepath.Base(dir)
			// Show parent directory for context
			parent := filepath.Base(filepath.Dir(dir))
			if parent != "." && parent != "/" {
				displayName = parent + "/" + displayName
			}
		}

		// Append window count if available
		if i < len(m.workspaceWindowCounts) {
			n := m.workspaceWindowCounts[i]
			if n == 1 {
				displayName += " (1 win)"
			} else {
				displayName += fmt.Sprintf(" (%d wins)", n)
			}
		}

		lineY := y + 2 + i
		lineText := "  " + displayName

		// Truncate if needed
		maxTextLen := maxWidth - 2
		if len(lineText) > maxTextLen {
			lineText = lineText[:maxTextLen-3] + "..."
		}

		fg := fgColor
		bg := bgColor
		if i == m.workspacePickerSelected {
			// Highlight selected
			fg = bgColor
			bg = fgColor
			lineText = ">" + lineText[1:]
		}

		for j, ch := range lineText {
			buf.SetCell(x+j, lineY, ch, fg, bg, 0)
		}
		// Fill rest of line with background
		for j := len(lineText); j < maxWidth; j++ {
			buf.SetCell(x+j, lineY, ' ', fg, bg, 0)
		}
	}

	// Footer hint
	hint := "\u2191\u2193: Navigate  Enter: Load  Esc: Cancel"
	hintY := y + maxHeight - 1
	hintX := x + (maxWidth-len(hint))/2
	for i, ch := range hint {
		buf.SetCell(hintX+i, hintY, ch, subtleColor, bgColor, 0)
	}
}

func (m *Model) workspaceProjectDir() string {
	if m.activeWorkspacePath != "" {
		return workspace.ProjectDirFromPath(m.activeWorkspacePath)
	}
	if m.projectConfig != nil {
		return m.projectConfig.ProjectDir
	}
	return ""
}

// blockUnreadableWorkspace stops autosave from replacing a workspace file that
// failed to load, so a damaged or unreadable file is never silently lost.
func (m *Model) blockUnreadableWorkspace(path string, err error) {
	m.workspaceSaveBlocked = true
	m.notifications.Push("Workspace Unreadable", fmt.Sprintf("%v. Saving is paused until %s is fixed or removed.", err, path), notification.Warning)
}
