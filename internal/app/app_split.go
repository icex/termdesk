package app

import (
	"os"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/icex/termdesk/internal/terminal"
	"github.com/icex/termdesk/internal/window"
	"github.com/icex/termdesk/pkg/geometry"
)

// splitPane splits the focused pane in the given direction.
func (m *Model) splitPane(dir window.SplitDir) tea.Cmd {
	fw := m.wm.FocusedWindow()
	if fw == nil || fw.Minimized || fw.Exited {
		return nil
	}
	if m.totalTerminalCount() >= maxWindows {
		return nil
	}

	oldRoot, oldFocus := fw.SplitRoot.Clone(), fw.FocusedPane
	// Determine which terminal to split
	currentTermID := fw.ID
	if fw.IsSplit() && fw.FocusedPane != "" {
		currentTermID = fw.FocusedPane
	}

	area := fw.ContentRect()
	if fw.IsSplit() {
		area = fw.SplitRoot.PaneRectForTerm(currentTermID, area)
	}
	if (dir == window.SplitHorizontal && area.Width < 2*window.MinPaneSize+1) || (dir == window.SplitVertical && area.Height < 2*window.MinPaneSize+1) {
		return nil
	}
	// Generate ID for the new pane terminal
	newTermID := newWindowID()

	if fw.SplitRoot == nil {
		// First split: create tree with existing terminal and new terminal
		fw.SplitRoot = &window.SplitNode{
			Dir:   dir,
			Ratio: 0.5,
			Children: [2]*window.SplitNode{
				{TermID: currentTermID},
				{TermID: newTermID},
			},
		}
		fw.FocusedPane = currentTermID
	} else {
		// Recursive split: replace the focused leaf
		newNode := &window.SplitNode{
			Dir:   dir,
			Ratio: 0.5,
			Children: [2]*window.SplitNode{
				{TermID: currentTermID},
				{TermID: newTermID},
			},
		}
		fw.SplitRoot.ReplaceLeaf(currentTermID, newNode)
	}

	// Compute pane layouts to size terminals
	cr := fw.SplitContentRect()
	panes := fw.SplitRoot.Layout(cr)

	// Find the new pane's rect for terminal sizing
	var newRect geometry.Rect
	for _, p := range panes {
		if p.TermID == newTermID {
			newRect = p.Rect
			break
		}
	}
	if newRect.Width <= 0 || newRect.Height <= 0 {
		// Area too small to split — revert
		fw.SplitRoot = oldRoot
		fw.FocusedPane = oldFocus
		return nil
	}

	// Create the new terminal
	graphicsEnv := m.graphicsEnv(newTermID)
	workDir := fw.WorkDir
	if workDir == "" {
		workDir, _ = os.Getwd()
	}
	term, err := terminal.NewShell(newRect.Width, newRect.Height,
		m.cellPixelW, m.cellPixelH, workDir, graphicsEnv...)
	if err != nil {
		// Revert split
		fw.SplitRoot = oldRoot
		fw.FocusedPane = oldFocus
		return nil
	}

	fg, bg := m.windowContentDefaults(fw)
	term.SetDefaultColors(fg, bg)
	m.terminals[newTermID] = term
	m.termCreatedAt[newTermID] = time.Now()
	// The kitty callback uses whatever ID was passed to spawnPTYReader as its
	// geometry key. For split panes that's the pane ID, so we have to seed
	// the window's geometry under the pane ID too — otherwise the callback
	// bails at kittyWindowGeom.Load and images silently never render.
	updateKittyGeom(newTermID, fw)
	m.spawnPTYReader(newTermID, term)

	// Resize the existing terminal to its new (smaller) pane rect
	for _, p := range panes {
		if p.TermID == currentTermID {
			if t := m.terminals[currentTermID]; t != nil {
				t.Resize(p.Rect.Width, p.Rect.Height)
			}
			break
		}
	}

	// Focus the new pane
	fw.FocusedPane = newTermID

	// Enter terminal mode if not already
	if m.inputMode == ModeNormal {
		m.inputMode = ModeTerminal
	}

	return nil
}

// closeFocusedPane closes the currently focused pane in a split window.
func (m *Model) closeFocusedPane() {
	fw := m.wm.FocusedWindow()
	if fw == nil || !fw.IsSplit() || fw.FocusedPane == "" {
		return
	}
	m.closePane(fw, fw.FocusedPane)
}

// closePane closes a pane of a split window, which need not be the focused one.
func (m *Model) closePane(w *window.Window, termID string) {
	// Close the terminal
	m.closeTerminal(termID)
	if termID == w.ID {
		// The window's command ran in this pane, the others are shells.
		w.Command, w.Args = "", nil
	}

	// Remove the leaf from the tree
	newRoot := w.SplitRoot.RemoveLeaf(termID)

	if newRoot == nil {
		// All panes gone — close the window
		m.closeWindow(w)
		return
	}

	if newRoot.IsLeaf() {
		// Revert to single-terminal mode
		remainingID := newRoot.TermID
		if remainingID != w.ID {
			// Remap: the remaining pane terminal must be keyed by window ID
			// for compatibility with all existing code paths
			if term := m.terminals[remainingID]; term != nil {
				delete(m.terminals, remainingID)
				m.terminals[w.ID] = term
				updateKittyGeom(w.ID, w)
				m.connectTerminal(w.ID, term)
			}
			m.closeTerminal(remainingID) // only forgets what is kept for the old ID
			// Track redirect so PtyClosedMsg from old goroutine finds the window
			m.paneRedirect[remainingID] = w.ID
			// Update any active copy snapshot
			if m.copySnapshot != nil && m.copySnapshot.WindowID == remainingID {
				m.copySnapshot.WindowID = w.ID
			}
		}
		w.SplitRoot = nil
		w.FocusedPane = ""
		m.resizeTerminalForWindow(w)
		return
	}

	// Multiple panes remain
	w.SplitRoot = newRoot
	if newRoot.FindLeaf(w.FocusedPane) == nil {
		w.FocusedPane = newRoot.AllTermIDs()[0]
	}
	m.resizeAllPanes(w)
}

// focusNextPane cycles focus to the next pane in the split window.
func (m *Model) focusNextPane() {
	fw := m.wm.FocusedWindow()
	if fw == nil || !fw.IsSplit() {
		return
	}
	ids := fw.SplitRoot.AllTermIDs()
	if len(ids) < 2 {
		return
	}
	current := fw.FocusedPane
	for i, id := range ids {
		if id == current {
			fw.FocusedPane = ids[(i+1)%len(ids)]
			return
		}
	}
	fw.FocusedPane = ids[0]
}

// focusPrevPane cycles focus to the previous pane in the split window.
func (m *Model) focusPrevPane() {
	fw := m.wm.FocusedWindow()
	if fw == nil || !fw.IsSplit() {
		return
	}
	ids := fw.SplitRoot.AllTermIDs()
	if len(ids) < 2 {
		return
	}
	current := fw.FocusedPane
	for i, id := range ids {
		if id == current {
			fw.FocusedPane = ids[(i-1+len(ids))%len(ids)]
			return
		}
	}
	fw.FocusedPane = ids[0]
}

// focusPaneInDirection moves focus to the pane in the given direction.
func (m *Model) focusPaneInDirection(action string) {
	fw := m.wm.FocusedWindow()
	if fw == nil || !fw.IsSplit() {
		return
	}
	cr := fw.SplitContentRect()
	panes := fw.SplitRoot.Layout(cr)
	if len(panes) < 2 {
		return
	}

	// Find current pane's rect center
	var curRect geometry.Rect
	for _, p := range panes {
		if p.TermID == fw.FocusedPane {
			curRect = p.Rect
			break
		}
	}
	if curRect.Width == 0 {
		return
	}
	cx := curRect.X + curRect.Width/2
	cy := curRect.Y + curRect.Height/2

	// Find the best candidate in the given direction
	bestID := ""
	bestDist := 1<<31 - 1
	for _, p := range panes {
		if p.TermID == fw.FocusedPane {
			continue
		}
		px := p.Rect.X + p.Rect.Width/2
		py := p.Rect.Y + p.Rect.Height/2
		dx := px - cx
		dy := py - cy

		match := false
		switch action {
		case "pane_left":
			match = dx < 0
		case "pane_right":
			match = dx > 0
		case "pane_up":
			match = dy < 0
		case "pane_down":
			match = dy > 0
		}
		if !match {
			continue
		}
		dist := dx*dx + dy*dy
		if dist < bestDist {
			bestDist = dist
			bestID = p.TermID
		}
	}
	if bestID != "" {
		fw.FocusedPane = bestID
	}
}

// resizeAllPanes resizes all pane terminals in a split window to match their layout rects.
func (m *Model) resizeAllPanes(w *window.Window) {
	if !w.IsSplit() {
		return
	}
	cr := w.SplitContentRect()
	panes := w.SplitRoot.Layout(cr)
	for _, p := range panes {
		if t := m.terminals[p.TermID]; t != nil {
			if p.Rect.Width > 0 && p.Rect.Height > 0 &&
				(t.Width() != p.Rect.Width || t.Height() != p.Rect.Height) {
				t.Resize(p.Rect.Width, p.Rect.Height)
			}
		}
	}
}

// totalTerminalCount returns the total number of terminals (including split panes).
func (m *Model) totalTerminalCount() int {
	count := 0
	for _, w := range m.wm.Windows() {
		if w.IsSplit() {
			count += w.SplitRoot.PaneCount()
		} else {
			count++
		}
	}
	return count
}

// windowForTerminal finds the window that owns a terminal (by terminal ID).
// For unsplit windows, termID == windowID. For split panes, searches the split tree.
func (m *Model) windowForTerminal(termID string) *window.Window {
	return findTerminalWindow(m.wm, termID)
}

// anyWindowForTerminal is windowForTerminal for all open workspaces. It also
// tells whether the window is in a background workspace.
func (m *Model) anyWindowForTerminal(termID string) (w *window.Window, background bool) {
	if w := m.windowForTerminal(termID); w != nil {
		return w, false
	}
	for _, bg := range m.backgroundWorkspaces {
		if w := findTerminalWindow(bg.wm, termID); w != nil {
			return w, true
		}
	}
	return nil, false
}

func findTerminalWindow(wm *window.Manager, termID string) *window.Window {
	if w := wm.WindowByID(termID); w != nil {
		return w
	}
	for _, w := range wm.Windows() {
		if w.IsSplit() && w.SplitRoot.FindLeaf(termID) != nil {
			return w
		}
	}
	return nil
}

// paneAt returns the terminal of a window at a point, and its screen area. The
// ID is empty on borders and dividers.
func paneAt(w *window.Window, p geometry.Point) (string, geometry.Rect) {
	if !w.IsSplit() {
		if cr := w.ContentRect(); cr.Contains(p) {
			return w.ID, cr
		}
		return "", geometry.Rect{}
	}
	for _, pane := range w.SplitRoot.Layout(w.SplitContentRect()) {
		if pane.Rect.Contains(p) {
			return pane.TermID, pane.Rect
		}
	}
	return "", geometry.Rect{}
}

// terminalArea returns where a terminal is on the screen.
func (m *Model) terminalArea(termID string) geometry.Rect {
	if termID == quakeTermID {
		return geometry.Rect{Width: m.width, Height: max(int(m.quakeAnimH)-1, 1)}
	}
	if w := m.windowForTerminal(termID); w != nil {
		return m.paneRectForTerm(w, termID)
	}
	return geometry.Rect{}
}

// paneRectForTerm returns the screen rect for a pane terminal in a split window.
func (m *Model) paneRectForTerm(w *window.Window, termID string) geometry.Rect {
	if !w.IsSplit() {
		return w.ContentRect()
	}
	return w.SplitRoot.PaneRectForTerm(termID, w.SplitContentRect())
}
