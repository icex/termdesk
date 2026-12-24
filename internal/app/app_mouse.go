package app

import (
	"fmt"
	"os"
	"time"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/icex/termdesk/internal/contextmenu"
	"github.com/icex/termdesk/internal/launcher"
	"github.com/icex/termdesk/internal/settings"
	"github.com/icex/termdesk/internal/textwidth"
	"github.com/icex/termdesk/internal/window"
	"github.com/icex/termdesk/pkg/geometry"
)

func (m Model) handleMouseClick(mouse tea.Mouse) (tea.Model, tea.Cmd) {
	m.nativeSelection = nil
	m.mouseTermID = ""
	m.tabCycleCount = 0 // mouse click breaks tab cycle
	p := geometry.Point{X: mouse.X, Y: mouse.Y}

	// If modal is showing, handle tab clicks or dismiss
	if m.modal != nil {
		bounds := m.modal.Bounds(m.width, m.height)
		if mouse.X >= bounds.StartX && mouse.X < bounds.StartX+bounds.BoxW &&
			mouse.Y >= bounds.StartY && mouse.Y < bounds.StartY+bounds.BoxH {
			// Click inside modal — check for tab click
			if m.modal.Tabs != nil && len(m.modal.Tabs) > 0 {
				if mouse.Y == bounds.TabRow {
					// Compute which tab was clicked
					relX := mouse.X - bounds.StartX - 1 - bounds.HPad // -1 border, -hPad padding
					tabIdx := m.modal.TabAtX(relX)
					if tabIdx >= 0 && tabIdx < len(m.modal.Tabs) {
						m.modal.ActiveTab = tabIdx
						m.modal.ScrollY = 0
					}
					return m, nil
				}
			}
			// Click inside modal but not on a tab — absorb click (don't dismiss)
			return m, nil
		}
		// Click outside modal dismisses it
		m.modal = nil
		return m, nil
	}

	// Quake terminal absorbs clicks in its area, except on overlays in front of it
	if m.quakeVisible && m.quakeTerminal != nil && !m.quakeAnimating() && !m.hasActiveOverlay() {
		h := int(m.quakeAnimH)
		borderY := h - 1
		// Click on the bottom border starts drag resize
		if mouse.Y == borderY && borderY >= 0 {
			m.quakeDragActive = true
			m.quakeDragStartY = mouse.Y
			m.quakeDragStartH = h
			return m, nil
		}
		// Click inside content area
		if mouse.Y < borderY {
			m.pressInTerminal(quakeTermID, mouse)
			return m, nil
		}
	}

	// Context menu: any click outside dismisses, click on item selects
	if m.contextMenu != nil && m.contextMenu.Visible {
		cm := m.contextMenu
		if cm.Contains(mouse.X, mouse.Y) {
			relY := mouse.Y - cm.Y - 1 // -1 for top border
			idx := cm.ItemAtY(relY)
			if idx >= 0 && idx < len(cm.Items) && !cm.Items[idx].Disabled {
				action := cm.Items[idx].Action
				cm.Hide()
				if action != "" {
					return m.executeMenuAction(action)
				}
			}
			return m, nil
		}
		cm.Hide()
		return m, nil
	}

	// Right-click: context menu depends on mode
	if mouse.Button == tea.MouseRight {
		if m.hasActiveOverlay() {
			return m, nil
		}
		m.menuBar.CloseMenu()
		// Copy mode: show copy/paste context menu
		if m.inputMode == ModeCopy {
			m.contextMenu = contextmenu.CopyModeMenu(mouse.X, mouse.Y)
			m.contextMenu.Clamp(m.width, m.height)
			return m, nil
		}
		if fw := m.wm.FocusedWindow(); fw != nil && m.inputMode == ModeTerminal {
			if termID, _ := paneAt(fw, p); m.terminals[termID] != nil {
				if fw.IsSplit() {
					fw.FocusedPane = termID
				}
				m.pressInTerminal(termID, mouse)
				return m, nil
			}
		}
		return m.handleRightClick(mouse)
	}

	// If confirm dialog is showing, check for button clicks
	if m.confirmClose != nil {
		// Match lipgloss dialog dimensions: innerW + 2 (border), 5 rows (border+title+sep+buttons+border)
		innerW := textwidth.String(m.confirmClose.Title) + 4
		if innerW < 26 {
			innerW = 26
		}
		boxW := innerW + 2 // +2 for rounded border
		boxH := 5
		startX := (m.width - boxW) / 2
		startY := (m.height - boxH) / 2
		if startX < 0 {
			startX = 0
		}
		if startY < 0 {
			startY = 0
		}
		btnY := startY + 3 // row 3 = buttons (0=border, 1=title, 2=sep, 3=buttons)

		if mouse.Y == btnY && mouse.X > startX && mouse.X < startX+boxW-1 {
			midX := startX + boxW/2
			if mouse.X < midX {
				m.confirmClose.Selected = 0
				return m.confirmAccept()
			} else {
				m.confirmClose.Selected = 1
				m.confirmClose = nil
				return m, nil
			}
		}
		// Click outside the dialog dismisses it
		if mouse.X < startX || mouse.X >= startX+boxW || mouse.Y < startY || mouse.Y >= startY+boxH {
			m.confirmClose = nil
		}
		return m, nil
	}

	// Workspace picker: click on item loads it, click outside dismisses
	if m.workspacePickerVisible {
		bx, by, bw, bh := m.workspacePickerBounds()
		if mouse.X >= bx && mouse.X < bx+bw && mouse.Y >= by && mouse.Y < by+bh {
			itemY := mouse.Y - by - 2 // title(1) + border(1) = items start at relY=2
			if itemY >= 0 && itemY < len(m.workspaceList) {
				m.workspacePickerSelected = itemY
				m.workspacePickerVisible = false
				return m, m.loadSelectedWorkspace()
			}
			return m, nil
		}
		m.workspacePickerVisible = false
		return m, nil
	}

	// Settings panel mouse handling
	if m.settings.Visible {
		return m.handleSettingsClick(mouse)
	}

	// If exposé mode, click selects a window and maximizes it
	if m.exposeMode {
		if mouse.Y != m.height-1 && mouse.Y != 0 { // not dock or menubar
			m.selectExposeWindow(mouse.X, mouse.Y)
			m.exitExpose()
			m.inputMode = ModeNormal
			m.syncFocusInputMode()
		}
		return m, tickAnimation()
	}

	// Launcher: click inside selects item, click outside dismisses
	if m.launcher.Visible {
		lx, ly, lw, lh := m.launcherBounds()
		if mouse.X >= lx && mouse.X < lx+lw && mouse.Y >= ly && mouse.Y < ly+lh {
			// Click inside launcher — check if on a result item
			idx := m.launcherResultIdx(mouse.Y, ly)
			if idx >= 0 {
				m.launcher.SelectedIdx = idx
				entry := m.launcher.SelectedEntry()
				m.launcher.Hide()
				if entry != nil {
					if entry.Source == "registry" {
						return m.launchAppFromRegistry(entry.Command)
					}
					return m.launchExecEntry(entry.Command, nil)
				}
			}
			return m, nil
		}
		m.launcher.Hide()
		return m, nil
	}

	// The other overlays have no mouse support, but they cover the windows.
	if m.renameDialog != nil || m.bufferNameDialog != nil || m.newWorkspaceDialog != nil || m.themePicker != nil || m.tour.Active {
		return m, nil
	}
	// The bars can be used next to a list, unless the quake terminal is open.
	// The bell closes the notification center, for example.
	if m.hasActiveOverlay() && (m.quakeVisible || mouse.Y != 0 && mouse.Y != m.height-1) {
		return m, nil
	}

	// Check if click is on dock (bottom row) — skip when dock is hidden
	dockHidden := m.hideDockWhenMaximized && m.hasMaximizedWindow()
	if mouse.Y == m.height-1 && !dockHidden {
		idx := m.dock.ItemAtX(mouse.X)
		if idx < 0 || idx >= len(m.dock.Items) {
			// Clicked empty dock area — no mode change, just absorb
			return m, nil
		}
		if m.inputMode == ModeTerminal {
			m.inputMode = ModeNormal
		}
		item := m.dock.Items[idx]
		// Handle special dock items
		switch item.Special {
		case "launcher":
			m.launcher.Toggle()
			if m.launcher.Visible && m.launcher.NeedsExecScan() {
				m.launcher.MarkExecLoading()
				return m, launcher.ScanExecIndex()
			}
			return m, nil
		case "expose":
			if m.exposeMode {
				m.exitExpose()
			} else {
				m.enterExpose()
			}
			return m, tickAnimation()
		case "minimized":
			if w := m.wm.WindowByID(item.WindowID); w != nil {
				m.restoreMinimizedWindow(w)
				return m, tickAnimation()
			}
			return m, nil
		case "running":
			if w := m.wm.WindowByID(item.WindowID); w != nil {
				// If the window is already focused, minimize it
				if m.wm.FocusedWindow() != nil && m.wm.FocusedWindow().ID == w.ID {
					m.minimizeWindow(w)
					return m, tickAnimation()
				}
				// Otherwise, focus the window
				m.wm.FocusWindow(w.ID)
				m.inputMode = ModeTerminal
			}
			return m, nil
		}
		// Shortcut — always launch (focus existing for non-shell apps)
		m.inputMode = ModeNormal
		m.startDockPulse(idx)
		mdl, cmd := m.focusOrLaunchApp(item.Command)
		m = mdl.(Model)
		return m, tea.Batch(cmd, tickAnimation())
	}

	// Check if click is on menu bar (y=0)
	if mouse.Y == 0 {
		_, badgeX, barWidth := menuBarLayout(m.width, m.inputMode, m.prefixPending)
		if mouse.X >= badgeX {
			switch m.inputMode {
			case ModeTerminal:
				m.inputMode = ModeNormal
			case ModeCopy:
				m.exitCopyMode()
				m.inputMode = ModeTerminal
			default:
				m.inputMode = ModeTerminal
			}
			return m, nil
		}
		if m.inputMode == ModeTerminal {
			m.inputMode = ModeNormal
		}
		for _, zone := range m.menuBar.RightZones(barWidth) {
			if mouse.X >= zone.Start && mouse.X < zone.End {
				return m.handleMenuBarRightClick(zone.Type)
			}
		}
		idx := m.menuBar.MenuAtX(mouse.X)
		if idx >= 0 {
			if m.menuBar.IsOpen() && m.menuBar.OpenIndex == idx {
				m.menuBar.CloseMenu()
			} else {
				m.menuBar.OpenMenu(idx)
			}
		} else {
			m.menuBar.CloseMenu()
		}
		return m, nil
	}

	// Check if click is on open dropdown or submenu
	if m.menuBar.IsOpen() {
		positions := m.menuBar.MenuXPositions()
		dropX := positions[m.menuBar.OpenIndex]
		dropY := 1 // dropdown starts at row 1
		menu := m.menuBar.Menus[m.menuBar.OpenIndex]
		dropW, _ := m.menuBar.DropdownDimensions()

		// Check submenu click first (if visible)
		if m.menuBar.HasSubMenu() {
			parentItemY, parentWidth := m.menuBar.SubMenuParentIndex()
			subX := dropX + parentWidth
			subY := dropY + parentItemY + 1 // +1 for top border
			subItemIdx := m.menuBar.SubMenuItemAtY(mouse.Y - subY - 1)
			subW, _ := m.menuBar.SubMenuDimensions()
			if mouse.X >= subX && mouse.X < subX+subW && subItemIdx >= 0 {
				hovItem := menu.Items[m.menuBar.HoverIndex]
				if !hovItem.SubItems[subItemIdx].Disabled {
					m.menuBar.InSubMenu = true
					m.menuBar.SubHoverIndex = subItemIdx
					action := m.menuBar.SelectedAction()
					m.menuBar.CloseMenu()
					return m.executeMenuAction(action)
				}
				return m, nil
			}
		}

		itemIdx := m.menuBar.DropdownItemAtY(mouse.Y - dropY - 1) // -1 for top border
		if mouse.X >= dropX && mouse.X < dropX+dropW && itemIdx >= 0 {
			m.menuBar.HoverIndex = itemIdx
			item := menu.Items[itemIdx]
			// If clicking on a submenu parent, open the submenu
			if len(item.SubItems) > 0 {
				m.menuBar.EnterSubMenu()
				return m, nil
			}
			action := m.menuBar.SelectedAction()
			m.menuBar.CloseMenu()
			return m.executeMenuAction(action)
		}
		// Click outside dropdown closes it
		m.menuBar.CloseMenu()
	}

	// Clicking on toast notifications opens notification center
	if toasts := m.notifications.VisibleToasts(); len(toasts) > 0 {
		toastW := 44
		if toastW > m.width-4 {
			toastW = m.width - 4
		}
		toastX := m.width - toastW - 1
		toastY := 2
		toastEndY := toastY + len(toasts)*5 // each toast ~4 rows + 1 gap
		if mouse.X >= toastX && mouse.Y >= toastY && mouse.Y < toastEndY {
			m.notifications.ShowCenter()
			return m, nil
		}
	}

	// Find which window was clicked
	w := m.wm.WindowAt(p)
	if w == nil {
		// Clicked on desktop background
		if m.inputMode == ModeTerminal {
			m.inputMode = ModeNormal
		} else if m.inputMode == ModeCopy {
			m.exitCopyMode()
			m.inputMode = ModeNormal
		}
		return m, nil
	}

	// Copy mode belongs to one terminal: a click on another one ends it, and a
	// click on its own brings it back.
	termID, _ := paneAt(w, p)
	if termID == "" {
		termID = activeTermID(w)
	}
	if m.copySnapshotForWindow(termID) != nil {
		m.inputMode = ModeCopy
	} else if m.inputMode == ModeCopy {
		m.exitCopyMode()
	}

	// Focus the clicked window
	wasFocused := w.Focused
	m.wm.FocusWindow(w.ID)

	if !wasFocused {
		m.syncFocusInputMode()
	}

	// Determine what was clicked
	zone := window.HitTestWithTheme(w, p, m.theme.CloseButton, m.theme.MaxButton)

	// Exit copy mode before handling titlebar buttons. These bypass
	// executeAction(), so the copy mode exit there doesn't apply.
	if m.inputMode == ModeCopy && zone != window.HitContent && zone != window.HitTitleBar {
		m.exitCopyMode()
		m.inputMode = ModeNormal
	}

	switch zone {
	case window.HitCloseButton:
		if w.Exited {
			return m.closeExitedWindow(w.ID)
		}
		m.confirmClose = &ConfirmDialog{
			WindowID: w.ID,
			Title:    fmt.Sprintf("Close \"%s\"?", w.Title),
		}
		return m, nil

	case window.HitMinButton:
		m.minimizeWindow(w)
		return m, tickAnimation()

	case window.HitMaxButton:
		if w.Resizable {
			if !w.IsMaximized() || w.AutoMaximized {
				m.disablePersistentTiling()
			}
			from := w.Rect
			window.ToggleMaximize(w, m.wm.WorkArea())
			m.startWindowAnimation(w.ID, AnimMaximize, from, w.Rect)
			m.resizeTerminalForWindow(w)
		}
		return m, tickAnimation()

	case window.HitSnapLeftButton:
		if w.Resizable {
			from := w.Rect
			window.SnapLeft(w, m.wm.WorkArea())
			m.startWindowAnimation(w.ID, AnimSnap, from, w.Rect)
			m.resizeTerminalForWindow(w)
		}
		return m, tickAnimation()

	case window.HitSnapRightButton:
		if w.Resizable {
			from := w.Rect
			window.SnapRight(w, m.wm.WorkArea())
			m.startWindowAnimation(w.ID, AnimSnap, from, w.Rect)
			m.resizeTerminalForWindow(w)
		}
		return m, tickAnimation()

	case window.HitContent:
		if w.IsSplit() {
			// Split window: check separators first, then find pane
			cr := w.SplitContentRect()
			seps := w.SplitRoot.Separators(cr)
			for _, sep := range seps {
				if sep.Rect.Contains(p) {
					// Start separator drag
					m.drag = window.DragState{
						Active:     true,
						WindowID:   w.ID,
						Mode:       window.DragSeparator,
						StartMouse: p,
						StartRect:  w.Rect,
						SepNode:    sep.Node,
						SepDir:     sep.Dir,
					}
					return m, nil
				}
			}
		}
		if termID, _ := paneAt(w, p); m.terminals[termID] != nil {
			if w.IsSplit() {
				w.FocusedPane = termID
			}
			m.pressInTerminal(termID, mouse)
		}

	case window.HitTitleBar, window.HitBorderN, window.HitBorderS, window.HitBorderE,
		window.HitBorderW, window.HitBorderNE, window.HitBorderNW,
		window.HitBorderSE, window.HitBorderSW:
		dragMode := window.DragModeForZone(zone)
		canDrag := false
		if dragMode == window.DragMove {
			canDrag = w.Draggable
		} else if dragMode != window.DragNone {
			canDrag = w.Resizable
		}
		if canDrag {
			m.drag = window.DragState{
				Active:     true,
				WindowID:   w.ID,
				Mode:       dragMode,
				StartMouse: p,
				StartRect:  w.Rect,
			}
		}
	}

	return m, nil
}

func (m Model) handleMouseMotion(mouse tea.Mouse) (tea.Model, tea.Cmd) {
	// Quake bottom border drag resize
	if m.quakeDragActive && m.quakeTerminal != nil {
		delta := mouse.Y - m.quakeDragStartY
		newH := m.quakeDragStartH + delta
		if newH < 5 {
			newH = 5
		}
		maxH := m.height * 9 / 10
		if newH > maxH {
			newH = maxH
		}
		m.quakeAnimH = float64(newH)
		m.quakeTargetH = float64(newH)
		m.quakeAnimVel = 0
		// Update percentage to match
		m.quakeHeightPct = newH * 100 / m.height
		if m.quakeHeightPct < 10 {
			m.quakeHeightPct = 10
		}
		if m.quakeHeightPct > 90 {
			m.quakeHeightPct = 90
		}
		return m, nil
	}

	// Promote a deferred press to copy-mode selection on the first drag motion.
	// Triggered by clicks in terminals whose running app doesn't track mouse.
	if m.pendingSelActive {
		if m.promotePendingSelection(mouse) {
			return m, nil
		}
	}

	// Copy mode: extend selection on drag
	if m.copySnapshot != nil && m.selDragging {
		m.dragSelection(mouse.X, mouse.Y)
		return m, nil
	}

	// A drag belongs to the program that got the press, wherever it goes.
	if term := m.terminals[m.mouseTermID]; term != nil && mouse.Button != tea.MouseNone {
		m.trackNativeSelection(term, mouse)
		term.SendMouse(uv.MouseMotionEvent(localMouse(mouse, m.terminalArea(m.mouseTermID))))
		return m, nil
	}

	// Modal tab hover tracking
	if m.modal != nil && m.modal.Tabs != nil && len(m.modal.Tabs) > 0 {
		bounds := m.modal.Bounds(m.width, m.height)
		m.modal.HoverTab = -1
		if mouse.Y == bounds.TabRow &&
			mouse.X >= bounds.StartX+1+bounds.HPad &&
			mouse.X < bounds.StartX+bounds.BoxW-1 {
			relX := mouse.X - bounds.StartX - 1 - bounds.HPad
			m.modal.HoverTab = m.modal.TabAtX(relX)
		}
		return m, nil
	}

	// Workspace picker hover tracking
	if m.workspacePickerVisible {
		bx, by, bw, bh := m.workspacePickerBounds()
		if mouse.X >= bx && mouse.X < bx+bw && mouse.Y >= by && mouse.Y < by+bh {
			itemY := mouse.Y - by - 2
			if itemY >= 0 && itemY < len(m.workspaceList) {
				m.workspacePickerSelected = itemY
			}
		}
		return m, nil
	}

	// Context menu hover tracking
	if m.contextMenu != nil && m.contextMenu.Visible {
		if m.contextMenu.Contains(mouse.X, mouse.Y) {
			relY := mouse.Y - m.contextMenu.Y - 1
			m.contextMenu.HoverIndex = m.contextMenu.ItemAtY(relY)
		} else {
			m.contextMenu.HoverIndex = -1
		}
		return m, nil
	}

	// Settings panel hover tracking
	if m.settings.Visible {
		bounds := m.settings.Bounds(m.width, m.height)
		innerW := m.settings.InnerWidth(m.width)
		m.settings.HoverTab = -1
		if bounds.Contains(geometry.Point{X: mouse.X, Y: mouse.Y}) {
			relX := mouse.X - bounds.X - 1
			relY := mouse.Y - bounds.Y - 1
			if relY == settings.TabRow && relX >= 0 && relX < innerW {
				m.settings.HoverTab = m.settings.TabAtX(relX, innerW)
			}
			if idx := m.settings.ItemAtY(relY); idx >= 0 && !m.settings.TextEditing {
				m.settings.SetItem(idx)
			}
		}
		return m, nil
	}

	// Launcher hover tracking
	if m.launcher.Visible {
		lx, ly, lw, lh := m.launcherBounds()
		if mouse.X >= lx && mouse.X < lx+lw && mouse.Y >= ly && mouse.Y < ly+lh {
			if idx := m.launcherResultIdx(mouse.Y, ly); idx >= 0 {
				m.launcher.SelectedIdx = idx
			}
		}
		return m, nil
	}

	// Update dock hover + tooltip (skip when dock is hidden)
	dockHidden := m.hideDockWhenMaximized && m.hasMaximizedWindow()
	if mouse.Y == m.height-1 && !dockHidden {
		idx := m.dock.ItemAtX(mouse.X)
		m.dock.SetHover(idx)
		if idx >= 0 && idx < len(m.dock.Items) {
			m.tooltipText = m.dock.Items[idx].TooltipText()
			m.tooltipX = m.dock.ItemCenterX(idx)
			m.tooltipY = m.height - 2
		} else {
			m.tooltipText = ""
		}
	} else {
		m.dock.SetHover(-1)
		if m.tooltipText != "" {
			m.tooltipText = ""
		}
	}

	// Track menu label + widget hover on menu bar
	m.hoverMenuLabel = -1
	m.hoverWidgetName = ""
	if mouse.Y == 0 {
		// Check menu labels first
		m.hoverMenuLabel = m.menuBar.MenuAtX(mouse.X)

		// Check right-side widgets
		_, badgeX, barWidth := menuBarLayout(m.width, m.inputMode, m.prefixPending)
		if mouse.X < badgeX {
			for _, zone := range m.menuBar.RightZones(barWidth) {
				if mouse.X >= zone.Start && mouse.X < zone.End {
					m.hoverWidgetName = zone.Type
					break
				}
			}
		}
	}

	// Dropdown + submenu hover tracking (when menu is open)
	if m.menuBar.IsOpen() {
		positions := m.menuBar.MenuXPositions()
		dropX := positions[m.menuBar.OpenIndex]
		dropY := 1 // dropdown starts at row 1
		menu := m.menuBar.Menus[m.menuBar.OpenIndex]
		dropW, _ := m.menuBar.DropdownDimensions()

		// Check submenu hover first
		if m.menuBar.HasSubMenu() {
			parentItemY, parentWidth := m.menuBar.SubMenuParentIndex()
			subX := dropX + parentWidth
			subY := dropY + parentItemY + 1 // +1 for top border
			subW, _ := m.menuBar.SubMenuDimensions()
			subItemIdx := m.menuBar.SubMenuItemAtY(mouse.Y - subY - 1)
			if mouse.X >= subX && mouse.X < subX+subW && subItemIdx >= 0 {
				m.menuBar.SubHoverIndex = subItemIdx
			}
		}

		// Check dropdown item hover
		itemIdx := m.menuBar.DropdownItemAtY(mouse.Y - dropY - 1)
		if mouse.X >= dropX && mouse.X < dropX+dropW && itemIdx >= 0 {
			m.menuBar.HoverIndex = itemIdx
			// Auto-enter submenu on hover if item has sub-items
			if len(menu.Items[itemIdx].SubItems) > 0 && !m.menuBar.InSubMenu {
				m.menuBar.EnterSubMenu()
			} else if len(menu.Items[itemIdx].SubItems) == 0 && m.menuBar.InSubMenu {
				m.menuBar.ExitSubMenu()
			}
		}
	}

	if !m.drag.Active {
		// Track button hover for title bar highlight
		p := geometry.Point{X: mouse.X, Y: mouse.Y}
		m.hoverButtonZone = window.HitNone
		m.hoverButtonWindowID = ""
		if m.hasActiveOverlay() {
			return m, nil
		}
		if w := m.wm.WindowAt(p); w != nil {
			zone := window.HitTestWithTheme(w, p, m.theme.CloseButton, m.theme.MaxButton)
			switch zone {
			case window.HitCloseButton, window.HitMinButton, window.HitMaxButton,
				window.HitSnapLeftButton, window.HitSnapRightButton:
				m.hoverButtonZone = zone
				m.hoverButtonWindowID = w.ID
			}
		}

		// Focus follows mouse: auto-focus window under cursor
		if m.focusFollowsMouse {
			if w := m.wm.WindowAt(p); w != nil && !w.Focused {
				m.wm.FocusWindow(w.ID)
				if m.defaultTerminalMode {
					m.inputMode = ModeTerminal
				}
			}
		}

		// Programs can track the pointer without a button too.
		termID := m.focusedTermID()
		term, area := m.terminals[termID], m.terminalArea(termID)
		if term != nil && area.Contains(p) && mouse.Button == tea.MouseNone && term.HasMouseMotionMode() {
			term.SendMouse(uv.MouseMotionEvent(localMouse(mouse, area)))
		}
		return m, nil
	}

	p := geometry.Point{X: mouse.X, Y: mouse.Y}
	w := m.wm.WindowByID(m.drag.WindowID)
	if w == nil {
		m.drag = window.DragState{}
		return m, nil
	}

	// Separator drag: adjust split ratio
	if m.drag.Mode == window.DragSeparator && m.drag.SepNode != nil && w.IsSplit() {
		cr := w.SplitContentRect()
		node := m.drag.SepNode
		if m.drag.SepDir == window.SplitHorizontal {
			// Horizontal split: adjust ratio based on X position
			relX := p.X - cr.X
			totalW := cr.Width - 1 // subtract 1 for separator
			if totalW > 0 {
				newRatio := float64(relX) / float64(cr.Width)
				minR := float64(window.MinPaneSize) / float64(cr.Width)
				maxR := 1.0 - minR
				if newRatio < minR {
					newRatio = minR
				}
				if newRatio > maxR {
					newRatio = maxR
				}
				node.Ratio = newRatio
			}
		} else {
			// Vertical split: adjust ratio based on Y position
			relY := p.Y - cr.Y
			totalH := cr.Height - 1
			if totalH > 0 {
				newRatio := float64(relY) / float64(cr.Height)
				minR := float64(window.MinPaneSize) / float64(cr.Height)
				maxR := 1.0 - minR
				if newRatio < minR {
					newRatio = minR
				}
				if newRatio > maxR {
					newRatio = maxR
				}
				node.Ratio = newRatio
			}
		}
		// Don't resize terminals during drag — each resize sends SIGWINCH
		// which makes shells redraw their prompt, flooding the terminal.
		// The actual resize happens on mouse release in handleMouseRelease.
		// Invalidate the render cache so the separator position redraws.
		delete(m.windowCache, w.ID)
		return m, nil
	}

	// A tap often reports motion without moving (touch screens over ssh);
	// only a real drag may un-maximize or un-snap the window.
	if p == m.drag.StartMouse {
		return m, nil
	}

	// Un-maximize on drag move
	if m.drag.Mode == window.DragMove && w.IsMaximized() {
		window.Restore(w, m.wm.WorkArea())
		m.drag.StartRect = w.Rect
	}

	newRect := window.ApplyDrag(m.drag, p, m.wm.WorkArea())
	w.Rect = newRect
	w.Snap = window.SnapNone

	return m, nil
}

func (m Model) handleMouseRelease(mouse tea.Mouse) (tea.Model, tea.Cmd) {
	nativeCopy := m.finishNativeSelection(mouse)
	// A pending selection that was never promoted means the user clicked
	// without dragging — discard it.
	m.pendingSelActive = false

	// Finalize quake drag resize
	if m.quakeDragActive {
		m.quakeDragActive = false
		// Resize the terminal emulator to match the new height
		if m.quakeTerminal != nil {
			contentH := int(m.quakeAnimH) - 1 // minus bottom border
			if contentH < 1 {
				contentH = 1
			}
			m.quakeTerminal.Resize(m.width, contentH)
		}
		return m, nativeCopy
	}

	// Finalize selection drag in copy mode
	if m.selDragging {
		m.selDragging = false
		// If start == end (just a click with no drag), clear selection
		if m.selStart == m.selEnd {
			m.selActive = false
		}
		return m, nativeCopy
	}

	if m.drag.Active {
		// Resize terminal after drag completes.
		// Image refresh is handled by the Update wrapper's hidden→visible
		// transition (drag.Active becomes false → schedules ImageRefreshMsg).
		w := m.wm.WindowByID(m.drag.WindowID)
		if w != nil {
			m.resizeTerminalForWindow(w)
		}
		m.drag = window.DragState{}
		return m, nativeCopy
	}
	m.drag = window.DragState{}

	if term := m.terminals[m.mouseTermID]; term != nil {
		term.SendMouse(uv.MouseReleaseEvent(localMouse(mouse, m.terminalArea(m.mouseTermID))))
	}
	return m, nativeCopy
}

func (m Model) handleMouseWheel(mouse tea.Mouse) (tea.Model, tea.Cmd) {
	if m.hasActiveOverlay() || m.menuBar.IsOpen() {
		// Moves through lists and long texts, like the arrow keys.
		switch mouse.Button {
		case tea.MouseWheelUp:
			return m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyUp}))
		case tea.MouseWheelDown:
			return m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown}))
		}
		return m, nil
	}

	var termID string
	if m.quakeVisible && !m.quakeAnimating() && mouse.Y < int(m.quakeAnimH) {
		termID = quakeTermID
	} else if m.inputMode == ModeCopy && m.copySnapshot != nil {
		termID = m.copySnapshot.WindowID // wherever the pointer is
	} else {
		p := geometry.Point{X: mouse.X, Y: mouse.Y}
		if w := m.wm.WindowAt(p); w != nil {
			termID, _ = paneAt(w, p)
		}
	}
	term := m.terminals[termID]
	if term == nil {
		return m, nil
	}

	if m.copySnapshotForWindow(termID) == nil {
		// Turning it up shows the history (like tmux), unless the program
		// handles the mouse itself (nvim, htop, etc.).
		if mouse.Button != tea.MouseWheelUp || term.ScrollbackLen() == 0 || term.HasMouseMode() {
			term.SendMouse(uv.MouseWheelEvent(localMouse(mouse, m.terminalArea(termID))))
			return m, nil
		}
		mode := m.inputMode
		m.enterCopyModeForWindow(termID)
		if termID != m.focusedTermID() {
			m.inputMode = mode // the keyboard stays where it is
		}
	}
	m.wheelCopyMode(mouse.Button)
	return m, nil
}

func (m Model) handleRightClick(mouse tea.Mouse) (tea.Model, tea.Cmd) {
	p := geometry.Point{X: mouse.X, Y: mouse.Y}

	// Check if right-click is on a window title bar (iterate front→back)
	wins := m.wm.Windows()
	for i := len(wins) - 1; i >= 0; i-- {
		w := wins[i]
		if !w.Visible {
			continue
		}
		hit := window.HitTestWithTheme(w, p, m.theme.CloseButton, m.theme.MaxButton)
		if hit == window.HitTitleBar {
			m.wm.FocusWindow(w.ID)
			isTerm := m.terminals[w.ID] != nil || (w.IsSplit() && w.SplitRoot != nil)
			m.contextMenu = contextmenu.TitleBarMenu(mouse.X, mouse.Y, w.Resizable, w.IsSplit(), ctxMenuKB(m.keybindings), isTerm)
			m.contextMenu.Clamp(m.width, m.height)
			return m, nil
		}
		// If click is inside window content, it's not on desktop
		if hit != window.HitNone {
			break
		}
	}

	// Dock right-click: show context menu for dock item
	dockHidden := m.hideDockWhenMaximized && m.hasMaximizedWindow()
	if mouse.Y == m.height-1 && !dockHidden {
		idx := m.dock.ItemAtX(mouse.X)
		if idx >= 0 && idx < len(m.dock.Items) {
			item := m.dock.Items[idx]
			if item.WindowID != "" {
				// Right-click on a running/minimized window in dock
				m.wm.FocusWindow(item.WindowID)
				m.contextMenu = contextmenu.DockItemMenu(mouse.X, mouse.Y-1)
				m.contextMenu.Clamp(m.width, m.height)
				m.tooltipText = ""
				m.dock.SetHover(-1)
				return m, nil
			}
		}
	}

	// Desktop background right-click
	if mouse.Y > 0 && mouse.Y < m.height-1 {
		m.contextMenu = contextmenu.DesktopMenu(mouse.X, mouse.Y, ctxMenuKB(m.keybindings))
		m.contextMenu.Clamp(m.width, m.height)
		return m, nil
	}

	return m, nil
}

// handleMenuBarRightClick handles clicks on the right side of the menu bar.
func (m Model) handleMenuBarRightClick(zoneType string) (tea.Model, tea.Cmd) {
	switch zoneType {
	case "cpu", "mem":
		return m.focusOrLaunchApp("htop")
	case "clock":
		m.modal = &ModalOverlay{
			Title:    "Date & Time",
			HoverTab: -1,
			Lines: []string{
				time.Now().Format("Monday, January 2, 2006"),
				time.Now().Format("03:04:05 PM MST"),
			},
		}
	case "notification":
		m.notifications.ToggleCenter()
	case "workspace":
		cmd := m.toggleWorkspacePicker()
		return m, cmd
	case "user":
		home, _ := os.UserHomeDir()
		cmd := m.createTerminalWindow(TerminalWindowOpts{WorkDir: home})
		return m, cmd
	case "git":
		return m.focusOrLaunchApp("lazygit")
	case "docker":
		return m.focusOrLaunchApp("lazydocker")
	default:
		// Check custom widgets for onClick handler
		if cw, ok := m.customWidgets[zoneType]; ok && cw.OnClick != "" {
			return m.focusOrLaunchApp(cw.OnClick)
		}
	}
	return m, nil
}

// workspacePickerBounds returns the screen bounds of the workspace picker overlay.
// Must match the layout logic in renderWorkspacePicker().
func (m Model) workspacePickerBounds() (x, y, w, h int) {
	maxW := 70
	if m.width < maxW {
		maxW = m.width - 4
	}
	maxH := len(m.workspaceList) + 4
	if maxH > m.height-4 {
		maxH = m.height - 4
	}
	startX := (m.width - maxW) / 2
	startY := (m.height - maxH) / 2
	return startX, startY, maxW, maxH
}

// launcherResultIdx returns which result index the mouse is on, or -1 if not on a result.
// mouseY is the screen Y, boundsY is the launcher top edge.
func (m Model) launcherResultIdx(mouseY, boundsY int) int {
	relY := mouseY - boundsY - 7 // border(1) + 6 header lines
	maxResults := min(launcher.VisibleRows, len(m.launcher.Results))
	if relY >= 0 && relY < maxResults {
		return m.launcher.Scroll + relY
	}
	return -1
}

// launcherBounds returns the approximate screen bounds of the launcher modal.
// Must match the layout logic in RenderLauncher().
func (m Model) launcherBounds() (x, y, w, h int) {
	boxW := 56
	if boxW > m.width-4 {
		boxW = m.width - 4
	}
	// Inner content lines: spacer, title, sep, search, sep, spacer, results..., spacer, sep, footer, spacer
	maxResults := min(launcher.VisibleRows, len(m.launcher.Results))
	if maxResults == 0 {
		maxResults = 1 // "No results" line
	}
	innerH := 6 + maxResults + 3 // 6 header + results + 3 footer (spacer+sep+footer+spacer → 4, minus overlap)
	if len(m.launcher.Suggestions) > 0 {
		innerH += 2 // sep + suggestions
	}
	innerH += 1 // extra spacer
	// Add 2 for border
	totalH := innerH + 2
	totalW := boxW + 2 // border adds 2
	startX := (m.width - totalW) / 2
	startY := (m.height - totalH) / 3
	if startX < 0 {
		startX = 0
	}
	if startY < 1 {
		startY = 1
	}
	return startX, startY, totalW, totalH
}

// localMouse returns a mouse position relative to an area of the screen, and
// moves it to the closest edge if it is outside of the area.
func localMouse(mouse tea.Mouse, area geometry.Rect) uv.Mouse {
	return uv.Mouse{
		X:      max(min(mouse.X-area.X, area.Width-1), 0),
		Y:      max(min(mouse.Y-area.Y, area.Height-1), 0),
		Button: mouse.Button,
		Mod:    mouse.Mod,
	}
}

// pressInTerminal handles a press of a mouse button on a terminal: it selects
// text in copy mode and with Shift, everything else is up to the program.
func (m *Model) pressInTerminal(termID string, mouse tea.Mouse) {
	term := m.terminals[termID]
	if term == nil {
		return
	}
	if m.inputMode == ModeCopy || mouse.Mod&tea.ModShift != 0 {
		if m.copySnapshotForWindow(termID) == nil {
			m.enterCopyModeForWindow(termID)
		}
		m.startSelection(mouse.X, mouse.Y)
		return
	}
	m.inputMode = ModeTerminal
	area := m.terminalArea(termID)
	if term.HasMouseMode() {
		m.beginNativeSelection(term, area, mouse)
		term.SendMouse(uv.MouseClickEvent(localMouse(mouse, area)))
		m.mouseTermID = termID
	} else if mouse.Button == tea.MouseLeft {
		// Dragging selects text if the program does not track the mouse.
		m.pendingSelActive = true
		m.pendingSelTermID = termID
		m.pendingSelX, m.pendingSelY = mouse.X, mouse.Y
	}
}

// promotePendingSelection starts selecting text on the first drag motion after
// a press, and returns whether it did.
func (m *Model) promotePendingSelection(mouse tea.Mouse) bool {
	if mouse.X == m.pendingSelX && mouse.Y == m.pendingSelY {
		return false // no motion yet
	}
	m.pendingSelActive = false
	if m.terminals[m.pendingSelTermID] == nil || m.focusedTermID() != m.pendingSelTermID {
		return false
	}
	m.enterCopyModeForWindow(m.pendingSelTermID)
	m.startSelection(m.pendingSelX, m.pendingSelY)
	m.dragSelection(mouse.X, mouse.Y)
	return true
}
