package app

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/icex/termdesk/internal/config"
	"github.com/icex/termdesk/internal/launcher"
	"github.com/icex/termdesk/internal/logging"
	"github.com/icex/termdesk/internal/notification"
	"github.com/icex/termdesk/internal/widget"
	"github.com/icex/termdesk/internal/workspace"
	"github.com/icex/termdesk/pkg/geometry"
)

const workspaceRestoreSizeSettle = 150 * time.Millisecond

// The smallest screen that menus, dialogs and windows are laid out for. A
// smaller terminal shows the top left part of it.
const (
	minScreenWidth  = 20
	minScreenHeight = 5
)

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if news, ok := msg.(terminalNewsMsg); ok {
		var cmds []tea.Cmd
		for _, msg := range news {
			next, cmd := m.Update(msg)
			m, cmds = next.(Model), append(cmds, cmd)
		}
		return m, tea.Batch(cmds...)
	}

	var updateStart time.Time
	if m.perf != nil && m.perf.enabled {
		updateStart = time.Now()
	}
	layout := ""
	if m.imageState.drawn || m.kittyPass != nil && m.kittyPass.HasPlacements() {
		layout = m.windowLayoutKey()
	}
	cover := m.imageCover()
	focused := m.wm.FocusedWindow()
	retModel, retCmd := m.handleUpdate(msg)

	// CRITICAL: Use retModel (post-handleUpdate state) for overlay checks.
	// Using the pre-update `m` would see stale overlay state — e.g. a context
	// menu that was just dismissed still shows as active, permanently hiding
	// images because hasActiveOverlay() returns true on the old state.
	ret := retModel.(Model)
	ret.syncCopyMode()
	if fw := ret.wm.FocusedWindow(); fw == nil {
		ret.dropIdleTerminalMode()
	} else if fw.Minimized && (ret.contextMenu == nil || !ret.contextMenu.Visible) {
		// Only its menu in the dock needs a window that cannot be seen.
		ret.wm.FocusNextVisible()
		ret.dropIdleTerminalMode()
	}
	if ret.tilingMode && ret.wm.FocusedWindow() != focused {
		ret.wm.Uncover() // that window can hide other tiles
	}
	// Arm expiry only when a tooltip is shown or changed. Motion within the
	// same dock item must not enqueue a timer for every pointer event.
	if ret.tooltipText != "" && (ret.tooltipText != m.tooltipText ||
		ret.tooltipX != m.tooltipX || ret.tooltipY != m.tooltipY ||
		ret.tooltipGeneration != m.tooltipGeneration) {
		ret.tooltipGeneration++
		generation := ret.tooltipGeneration
		retCmd = appendCmd(retCmd, tea.Tick(tooltipLifetime, func(time.Time) tea.Msg {
			return tooltipExpiredMsg(generation)
		}))
	}
	// Whatever started an animation, its ticks start here and only once.
	if ret.hasActiveAnimations() && !ret.animTicking {
		ret.animTicking = true
		retCmd = appendCmd(retCmd, tickAnimation())
	}

	// --- Unified image suppression (Kitty + sixel/iTerm2) ---
	//
	// Images are hidden during any visual movement (drag, animation, scroll)
	// and re-shown once the UI settles. This prevents:
	//   - Kitty trail artifacts (old placement stays until replaced)
	//   - Sixel pixel corruption (no "delete" command for raw pixels)
	//   - Performance overhead from per-frame refresh during 60fps events
	//
	// Deferred refresh via ImageRefreshMsg ensures sixel/iTerm2 data arrives
	// AFTER the frame render, see refreshImages.
	// The refreshPending flag deduplicates: at most ONE ImageRefreshMsg queued.
	newLayout := layout != "" && ret.windowLayoutKey() != layout
	hasKitty := ret.kittyPass != nil && ret.kittyPass.HasPlacements()
	hasImages := ret.imagePass != nil && ret.imagePass.HasImagePlacements()

	if hasKitty || hasImages {
		shouldSuppress := ret.drag.Active ||
			ret.hasActiveAnimations() ||
			ret.inputMode == ModeCopy

		switch {
		case shouldSuppress:
			// Hide all images once when entering suppressed state.
			if !ret.imageState.hidden {
				ret.imageState.hidden = true
				if hasKitty {
					ret.kittyPass.HideAllPlacements()
				}
				// Sixel/iTerm2: just stop rendering (no erase command exists).
			}
			ret.imageState.refreshPending = false // cancel any pending

		case ret.imageState.hidden:
			// Transition from hidden → visible. Schedule ONE deferred refresh.
			ret.imageState.hidden = false
			ret.imageState.refreshPending = true
			retCmd = appendCmd(retCmd, refreshImages(hasImages))

		default:
			// Normal (visible) state — handle per-event refresh.
			refresh := newLayout && hasKitty || ret.imageCover() != cover
			switch msg := msg.(type) {
			case ImageRefreshMsg:
				// Deferred refresh arrived. Refresh both protocols.
				if hasKitty {
					ret.refreshKittyPlacements()
				}
				if hasImages {
					ret.refreshImagePlacements()
				}
			case PtyOutputMsg:
				// Refresh only if the output has scrolled: drawing sixel and
				// iTerm2 images again for every frame would flicker. But output
				// can overwrite cells under a stale placement (yazi switching
				// from image to text preview), so look for those every time.
				if hasKitty {
					ret.pruneStaleKittyOnly()
				}
				refresh = refresh || ret.outputMovedImages(msg.WindowID)
			case tea.RawMsg, CursorBlinkMsg, SystemStatsMsg, CleanupMsg,
				CustomWidgetResultMsg, BuiltinWidgetDataMsg,
				tea.MouseMotionMsg, tea.MouseWheelMsg,
				tea.MouseClickMsg, tea.MouseReleaseMsg,
				BellMsg, TerminalClipboardMsg,
				WorkspaceAutoSaveMsg, WorkspaceDiscoveryMsg,
				ResizeSettleTickMsg:
				// No-op events unless they have changed the layout, like a
				// click that raises a window or opens a menu: no image-relevant
				// content churn. Skipping these prevents flicker. ImagesChangedMsg is
				// intentionally NOT here — new placements arrive Hidden=true
				// and need a refresh cycle to emit the SHOW command.
			default:
				// Position-affecting event (window move, resize, focus,
				// new image arrival).
				refresh = true
			}
			// Schedule ONE deferred refresh if not already pending (prevents flooding).
			if refresh && !ret.imageState.refreshPending {
				ret.imageState.refreshPending = true
				retCmd = appendCmd(retCmd, refreshImages(hasImages))
			}
		}
	}

	// Flush pending Kitty graphics through BT's synchronized output pipeline.
	// Writing to /dev/tty races with BT's async renderer (different fd, same
	// terminal device). By using tea.Raw, the output goes through p.outputBuf
	// → p.flush() → p.output, which is serialized with p.renderer.flush()
	// in the same ticker goroutine. No interleaving, no cursor corruption.
	if ret.kittyPass != nil && ret.kittyPass.HasPending() {
		retCmd = appendCmd(retCmd, tea.Raw(kittyOutput{ret.kittyPass}))
	}

	// Bubble Tea leaves out cells that have not changed, so the pixels of images,
	// which it does not know about, stay behind when their window moves. Repaint
	// everything and put the images back after that frame.
	if newLayout && m.imageState.drawn {
		ret.imageState.drawn = false
		retCmd = appendCmd(retCmd, tea.ClearScreen)
		retCmd = appendCmd(retCmd, refreshImages(true))
	}

	// Flush pending sixel/iTerm2 image data through the same pipeline.
	if ret.imagePending != nil && len(ret.imagePending.data) > 0 {
		ret.imageState.drawn = true
		raw := tea.Raw(keepCursor(ret.imagePending.data))
		ret.imagePending.data = nil // release backing array (can be multi-MB for images)
		if retCmd != nil {
			retCmd = tea.Batch(retCmd, raw)
		} else {
			retCmd = raw
		}
	}
	if ret.perf != nil && ret.perf.enabled {
		ret.perf.recordUpdate(time.Since(updateStart))
	}
	return ret, retCmd
}

// imageDelay is how long sixel and iTerm2 images wait for the frame that is due
// next, which would draw over their pixels. Bubble Tea draws 60 frames a second.
const imageDelay = 25 * time.Millisecond

// refreshImages asks for a refresh of the images. Kitty images have a layer of
// their own and need not wait.
func refreshImages(pixels bool) tea.Cmd {
	if !pixels {
		return func() tea.Msg { return ImageRefreshMsg{} }
	}
	return tea.Tick(imageDelay, func(time.Time) tea.Msg { return ImageRefreshMsg{} })
}

// windowLayoutKey tells which windows are shown and where, back to front.
func (m Model) windowLayoutKey() string {
	var b strings.Builder
	for _, w := range m.wm.Windows() {
		if w.Visible && !w.Minimized {
			fmt.Fprintf(&b, "%s%v ", w.ID, w.Rect)
		}
	}
	return b.String() + "."
}

// keepCursor returns raw output that leaves the cursor where it is: Bubble Tea
// moves it relative to the place where its last frame ended.
func keepCursor(output []byte) string {
	return ansi.SaveCursor + string(output) + ansi.RestoreCursor
}

func (m Model) handleUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	dirty := true
	defer func() {
		if dirty {
			m.cache.updateGen++ // invalidate view cache for this Update cycle
		}
	}()

	// Update dock running indicators in Update(), not View().
	// Calling this in View() mutated shared state (dock is a pointer) on every
	// render frame, causing dock slice corruption during rapid animations.
	m.updateDockRunning()
	// Touch terminals may send clicks without a preceding motion/leave event.
	// Clear transient hover state before handlers that can return early; dock
	// keyboard navigation can then show the newly selected item's tooltip.
	switch msg.(type) {
	case tea.KeyPressMsg, tea.MouseClickMsg, tea.MouseReleaseMsg, tea.MouseWheelMsg, tea.PasteMsg,
		tea.FocusMsg, tea.BlurMsg, tea.WindowSizeMsg:
		m.dismissTooltip()
	}

	// What the user types while the session starts is for the windows that it will have.
	switch msg.(type) {
	case tea.KeyPressMsg, tea.PasteMsg:
		if m.starting() {
			m.typedEarly = append(m.typedEarly, msg)
			return m, nil
		}
	case tea.MouseMsg:
		if len(m.typedEarly) > 0 {
			m.typedEarly = append(m.typedEarly, msg)
			return m, nil
		}
	}

	switch msg := msg.(type) {
	case tooltipExpiredMsg:
		if uint64(msg) != m.tooltipGeneration || m.tooltipText == "" {
			dirty = false
			return m, nil
		}
		m.dismissTooltip()
		return m, nil

	case tea.BlurMsg:
		return m, nil

	case tea.WindowSizeMsg:
		dbg("WindowSizeMsg: %dx%d", msg.Width, msg.Height)
		msg.Width = max(msg.Width, minScreenWidth)
		msg.Height = max(msg.Height, minScreenHeight)
		m.setScreenSize(msg.Width, msg.Height)
		m.lastWindowSizeAt = time.Now()
		m.wm.ClampAllWindows()
		m.updateDockReserved()
		for _, w := range m.wm.Windows() {
			m.finishWindowAnimation(w.ID) // it was heading for a place on the old screen
		}
		// Resize quake terminal to match new screen size
		if m.quakeTerminal != nil && m.quakeVisible {
			cols, rows := m.quakeContentSize()
			m.quakeTerminal.Resize(cols, rows)
			animating := m.quakeAnimating()
			m.quakeTargetH = float64(m.quakeFullHeight())
			if !animating {
				m.quakeAnimH = m.quakeTargetH
			}
		}
		// Launch wallpaper program terminal if configured and not yet running
		if m.wallpaperMode == "program" && m.wallpaperProgram != "" && m.wallpaperTerminal == nil {
			m.launchWallpaperTerminal()
		} else {
			m.resizeWallpaperTerminal()
		}
		m.resizeAllTerminals()
		m.leaveCopyMode()

		// Invalidate per-window render cache so stale buffers aren't reused.
		for k := range m.windowCache {
			delete(m.windowCache, k)
		}

		var cmds []tea.Cmd
		// Start a self-sustaining resize settle ticker that keeps triggering
		// View() calls for ~1s after resize. This ensures terminal content
		// updates as child apps respond to SIGWINCH. Same proven pattern as
		// AnimationTickMsg (tea.Tick works reliably, goroutines did not).
		if !m.resizeSettling {
			m.resizeSettling = true
			cmds = append(cmds, tickResizeSettle())
		}
		// Keep tiled workspaces in sync with the actual terminal size.
		if m.tilingMode && m.wm.VisibleCount() > 0 {
			m.applyTilingLayout()
		}

		// Trigger project auto-start if not already done and no workspace restore pending.
		if m.projectConfig != nil && !m.autoStartTriggered && !m.workspaceRestorePending && len(m.projectConfig.AutoStart) > 0 {
			m.autoStartTriggered = true
			cmds = append(cmds, m.runProjectAutoStart())
		}
		if len(cmds) > 0 {
			return m, tea.Batch(cmds...)
		}
		return m, nil

	case tea.FocusMsg:
		// Terminal regained focus (e.g. user switched back from another iTerm2 tab).
		// Exit copy mode so the user isn't stuck in vim-navigation after refocusing.
		if m.inputMode == ModeCopy {
			m.leaveCopyMode()
		}
		return m, nil

	case tea.KeyPressMsg:
		dbg("key: %s mode=%s prefix=%v", msg.String(), m.inputMode, m.prefixPending)
		return m.handleKeyPress(msg)

	case tea.MouseClickMsg:
		return m.handleMouseClick(tea.Mouse(msg))

	case tea.MouseMotionMsg:
		return m.handleMouseMotion(tea.Mouse(msg))

	case tea.MouseReleaseMsg:
		return m.handleMouseRelease(tea.Mouse(msg))

	case tea.MouseWheelMsg:
		return m.handleMouseWheel(tea.Mouse(msg))

	case tea.PasteMsg:
		// The outer terminal already supplied text. Cancel an outstanding
		// clipboard read so its reply/timeout cannot paste it a second time.
		if req := m.pasteRequest; req != nil {
			for _, reader := range req.readers {
				replyChildClipboard(reader, msg.Content)
			}
		}
		m.pasteRequest = nil
		if msg.Content != "" {
			m.clipboard.Copy(msg.Content)
		}
		return m, m.pasteText(msg.Content)

	case heldPaste:
		if m.pasteTarget() != msg.target {
			return m, nil // that shell has ended meanwhile
		}
		return m, m.pasteText(msg.text)

	case retryPasteMsg:
		return m.handleTypedEarly(nil)

	case terminalClipboardReadMsg:
		return m, m.requestChildClipboardRead(msg)

	case tea.ClipboardMsg:
		if m.pasteRequest != nil && (msg.Selection == 'c' || msg.Selection == 0) {
			req := m.pasteRequest
			m.pasteRequest = nil
			if msg.Content != "" {
				m.clipboard.Copy(msg.Content)
			}
			return m, m.finishClipboardPaste(req, msg.Content)
		}
		return m, nil

	case ClipboardTimeoutMsg:
		if req := m.pasteRequest; req != nil && req.generation == msg.generation {
			if msg.Arriving {
				req.fallback = "" // the terminal has another text
				return m, clipboardTimeout(msg.generation)
			}
			m.pasteRequest = nil
			return m, m.finishClipboardPaste(req, req.fallback)
		}
		return m, nil

	case tea.RawMsg:
		// BT feeds back RawMsg after processing our tea.Raw() cmds.
		// Nothing to do — the raw data was already written by p.execute().
		dirty = false
		return m, nil

	case ImageFlushMsg:
		// Queue sixel/iTerm2 image data for flushing via tea.Raw() wrapper.
		if len(msg.Data) > 0 {
			if msg.WindowID != "" {
				w, term := m.windowForTerminal(msg.WindowID), m.terminals[msg.WindowID]
				if w == nil || term == nil || !w.Visible || w.Minimized {
					return m, nil
				}
				r, y := m.paneRectForTerm(w, msg.WindowID), msg.Line-term.LinesScrolled()
				if y < 0 || y >= r.Height {
					return m, nil // scrolled away in the meantime
				}
				m.imagePending.data = fmt.Appendf(m.imagePending.data, "\x1b[%d;%dH", r.Y+y+1, r.X+msg.X+1)
			}
			m.imagePending.data = append(m.imagePending.data, msg.Data...)
		}
		return m, nil

	case ImageRefreshMsg:
		// Deferred image refresh catch-up. Don't dirty the cache —
		// no frame redraw needed, just re-send images at current positions.
		// It counts even if there are no images left, or it would seem to be
		// on its way for ever.
		m.imageState.refreshPending = false
		dirty = false
		return m, nil

	case ImageClearScreenMsg:
		// Force full repaint to overwrite stale sixel pixels that were
		// injected via tea.Raw() and invisible to BT's diff renderer.
		return m, tea.ClearScreen

	case CustomWidgetResultMsg:
		if cw, ok := m.customWidgets[msg.Name]; ok {
			cw.FinishRun(msg.Output, msg.Err)
		}
		return m, nil

	case BuiltinWidgetDataMsg:
		if m.widgetBar != nil {
			for _, w := range m.widgetBar.Widgets {
				switch ww := w.(type) {
				case *widget.DiskWidget:
					if msg.Refreshed["disk"] {
						ww.UsedPct = msg.DiskPct
					}
				case *widget.LoadWidget:
					if msg.Refreshed["load"] {
						ww.LoadAvg = msg.LoadAvg
						ww.NumCPU = msg.NumCPU
					}
				case *widget.GitBranchWidget:
					if msg.Refreshed["git"] {
						ww.Branch = msg.GitBranch
						ww.Dirty = msg.GitDirty
					}
				case *widget.DockerWidget:
					if msg.Refreshed["docker"] {
						ww.Count = msg.DockerCount
						ww.Available = msg.DockerAvail
					}
				case *widget.WeatherWidget:
					if msg.Refreshed["weather"] {
						ww.Text = msg.WeatherText
					}
				case *widget.MailWidget:
					if msg.Refreshed["mail"] {
						ww.Count = msg.MailCount
					}
				}
			}
		}
		return m, nil

	case BellMsg:
		// Bell rang in a terminal window.
		// Forward bell to parent terminal so the user's terminal/OS can notify.
		var cmds []tea.Cmd
		cmds = append(cmds, tea.Raw("\x07"))
		// Set HasBell on unfocused/minimized windows for visual indicator.
		if w, _ := m.anyWindowForTerminal(msg.WindowID); w != nil && !w.Focused {
			w.HasBell = true
		}
		return m, tea.Batch(cmds...)

	case TerminalClipboardMsg:
		// A child app copied via OSC 52. Mirror it into the clipboard ring and
		// relay it to the host terminal so the copy lands in the system
		// clipboard — the emulator would otherwise drop the sequence.
		if msg.Text == "" {
			return m, nil
		}
		m.clipboard.Copy(msg.Text)
		if msg.forwarded {
			return m, nil
		}
		return m, osc52SetCmd(msg.Text)

	case PtyOutputMsg:
		// PTY produced output — just re-render (goroutine handles reads)
		// Quake terminal output — just redraw, no window state to update
		if msg.WindowID == quakeTermID {
			m.termHasOutput[quakeTermID] = true
			return m, nil
		}
		w, background := m.anyWindowForTerminal(msg.WindowID)
		if w == nil {
			return m, nil // the wallpaper, or closed in the meantime
		}
		dirty = !background
		// Track first output for stuck terminal detection
		if !m.termHasOutput[msg.WindowID] {
			m.termHasOutput[msg.WindowID] = true
			w.Stuck = false
		}
		// Mark unfocused windows as having notifications and activity
		if !w.Focused {
			changed := false
			if !w.HasNotification {
				w.HasNotification = true
				changed = true
			}
			if !w.HasActivity {
				w.HasActivity = true
				changed = true
			}
			// If it's not visible and notification state didn't change, skip redraw.
			if !changed {
				if !w.Visible || w.Minimized {
					dirty = false
					return m, nil
				}
				wa := m.wm.WorkArea()
				frameRect := geometry.Rect{X: 0, Y: 0, Width: wa.Width, Height: wa.Height + wa.Y + m.wm.ReservedBottom()}
				if !w.Rect.Overlaps(frameRect) {
					dirty = false
					return m, nil
				}
			}
		}
		return m, nil

	case SystemStatsMsg:
		// Auto-dismiss expired toast notifications
		m.notifications.Tick()
		// Detect stuck terminals — no output after 5 seconds
		for _, w := range m.wm.Windows() {
			hasOutput := m.termHasOutput[w.ID]
			if !hasOutput && w.IsSplit() {
				// Check if any pane in the split has output
				for _, id := range w.SplitRoot.AllTermIDs() {
					if m.termHasOutput[id] {
						hasOutput = true
						break
					}
				}
			}
			if w.Exited || hasOutput {
				if w.Stuck {
					w.Stuck = false
				}
				continue
			}
			if created, ok := m.termCreatedAt[w.ID]; ok {
				w.Stuck = time.Since(created) > 5*time.Second
			}
		}
		// Update widget bar widgets
		if m.widgetBar != nil {
			for _, w := range m.widgetBar.Widgets {
				switch ww := w.(type) {
				case *widget.CPUWidget:
					ww.Update(msg.CPU)
				case *widget.MemoryWidget:
					ww.UsedGB = msg.MemGB
					ww.TotalGB = msg.MemTotalGB
				case *widget.BatteryWidget:
					ww.Pct = msg.BatPct
					ww.Charging = msg.BatCharging
					ww.Present = msg.BatPresent
				case *widget.NotificationWidget:
					ww.UnreadCount = m.notifications.UnreadCount()
				}
			}
		}
		// Refresh custom shell widgets asynchronously, each with its own command
		// so that a slow one does not hold up the others.
		var cmds []tea.Cmd
		cmds = append(cmds, m.tickSystemStats())
		for name, cw := range m.customWidgets {
			if cw.NeedsRefresh() {
				cw.MarkRun()
				command := cw.Command
				cmds = append(cmds, func() tea.Msg {
					output, err := widget.RunCommand(command)
					return CustomWidgetResultMsg{Name: name, Output: output, Err: err}
				})
			}
		}
		// Refresh slow built-in widgets in the same way (per-widget intervals).
		slowNeeded := make(map[string]bool)
		if m.widgetBar != nil {
			for _, w := range m.widgetBar.Widgets {
				switch ww := w.(type) {
				case *widget.DiskWidget:
					if ww.NeedsRefresh() {
						ww.MarkRefreshed()
						slowNeeded["disk"] = true
					}
				case *widget.LoadWidget:
					if ww.NeedsRefresh() {
						ww.MarkRefreshed()
						slowNeeded["load"] = true
					}
				case *widget.GitBranchWidget:
					if ww.NeedsRefresh() {
						ww.MarkRefreshed()
						slowNeeded["git"] = true
					}
				case *widget.DockerWidget:
					if ww.NeedsRefresh() {
						ww.MarkRefreshed()
						slowNeeded["docker"] = true
					}
				case *widget.WeatherWidget:
					if ww.NeedsRefresh() {
						ww.MarkRefreshed()
						slowNeeded["weather"] = true
					}
				case *widget.MailWidget:
					if ww.NeedsRefresh() {
						ww.MarkRefreshed()
						slowNeeded["mail"] = true
					}
				}
			}
		}
		for name := range slowNeeded {
			cmds = append(cmds, func() tea.Msg {
				msg := BuiltinWidgetDataMsg{Refreshed: map[string]bool{name: true}}
				switch name {
				case "disk":
					msg.DiskPct = widget.ReadDiskInfo()
					msg.Refreshed[name] = msg.DiskPct > 0 // 0: df failed or timed out
				case "load":
					msg.LoadAvg, msg.NumCPU = widget.ReadLoadAvg()
				case "git":
					msg.GitBranch, msg.GitDirty = widget.ReadGitBranch()
				case "docker":
					cnt := widget.ReadDockerCount()
					msg.DockerCount = cnt
					msg.DockerAvail = cnt >= 0
					if cnt < 0 {
						msg.DockerCount = 0
					}
				case "weather":
					msg.WeatherText = widget.ReadWeather()
				case "mail":
					msg.MailCount = widget.ReadMailCount()
				}
				return msg
			})
		}
		return m, tea.Batch(cmds...)

	case WorkspaceRestoreMsg:
		if m.workspaceRestorePending {
			// Wait until we have the real terminal size; restoring against the
			// default bootstrap bounds (80x24) causes incorrect tiny layouts.
			if !m.ready {
				return m, tea.Tick(10*time.Millisecond, func(time.Time) tea.Msg { return WorkspaceRestoreMsg{} })
			}
			// Debounce restore until size stabilizes. Some terminals/session
			// attaches emit an early small size followed by the real size.
			if !m.lastWindowSizeAt.IsZero() {
				elapsed := time.Since(m.lastWindowSizeAt)
				if elapsed < workspaceRestoreSizeSettle {
					wait := workspaceRestoreSizeSettle - elapsed
					return m, tea.Tick(wait, func(time.Time) tea.Msg { return WorkspaceRestoreMsg{} })
				}
			}
			m.workspaceRestorePending = false
			// Workspace loading priority:
			// 1. Project workspace (from .termdesk.toml project config)
			// 2. Last accessed workspace (from recent history)
			// 3. Global default workspace (~/.config/termdesk/workspace.toml)
			projectDir := m.workspaceProjectDir()
			restored := false

			// Priority 1: CWD workspace — always wins when projectDir is set.
			// Even if the workspace file is empty/missing, we claim this path
			// so auto-saves go to the right location (never fall through to
			// Priority 2/3 which would load a different project's workspace).
			if projectDir != "" {
				workspacePath := workspace.GetWorkspacePath(projectDir)
				m.activeWorkspacePath = workspacePath
				state, err := workspace.LoadWorkspace(projectDir)
				if err != nil {
					m.blockUnreadableWorkspace(workspacePath, err)
				} else if state != nil && len(state.Windows) > 0 {
					if m.restoreWorkspace(state, projectDir) {
						m.notifications.Push(
							"Workspace Restored",
							fmt.Sprintf("Restored %d window(s) from %s", len(state.Windows), filepath.Base(projectDir)),
							notification.Info,
						)
						recordWorkspaceAccess(workspacePath)
					}
				}
				restored = true
			}

			// Priority 2: Last accessed workspace from history
			if !restored {
				cfg := config.LoadUserConfig()
				for _, entry := range cfg.RecentWorkspaces {
					if entry.Path == "" {
						continue
					}
					// Skip if it's the CWD workspace we already tried
					if projectDir != "" && entry.Path == workspace.GetWorkspacePath(projectDir) {
						continue
					}
					entryDir := workspace.ProjectDirFromPath(entry.Path)
					if state, err := workspace.LoadWorkspace(entryDir); err == nil && state != nil && len(state.Windows) > 0 {
						m.activeWorkspacePath = entry.Path
						if m.restoreWorkspace(state, entryDir) {
							label := "last session"
							if entryDir != "" {
								label = filepath.Base(entryDir)
							}
							m.notifications.Push(
								"Workspace Restored",
								fmt.Sprintf("Restored %d window(s) from %s", len(state.Windows), label),
								notification.Info,
							)
							recordWorkspaceAccess(entry.Path)
						}
						restored = true
						break
					}
				}
			}

			// Priority 3: Global default workspace
			if !restored {
				workspacePath := workspace.GetWorkspacePath("")
				m.activeWorkspacePath = workspacePath
				state, err := workspace.LoadWorkspace("")
				if err != nil {
					m.blockUnreadableWorkspace(workspacePath, err)
				} else if state != nil && len(state.Windows) > 0 {
					if m.restoreWorkspace(state, "") {
						m.notifications.Push(
							"Workspace Restored",
							fmt.Sprintf("Restored %d window(s) from saved session", len(state.Windows)),
							notification.Info,
						)
						recordWorkspaceAccess(workspacePath)
					}
				}
			}

			// Trigger auto-start in a separate Update cycle so the restored
			// workspace state is fully committed before new windows are created.
			m.autoStartTriggered = true
			if m.projectConfig != nil && len(m.projectConfig.AutoStart) > 0 {
				m.autoStartPending = true
				return m, func() tea.Msg { return AutoStartMsg{} }
			}
			return m.handleTypedEarly(nil)
		}
		return m, nil

	case AutoStartMsg:
		// Run project auto-start in its own Update cycle (after workspace restore).
		// Skips commands already running from the restored workspace.
		cmd := m.runProjectAutoStart()
		m.autoStartPending = false
		return m.handleTypedEarly(cmd)

	case QuitSaveMsg:
		state := m.captureWorkspaceState()
		pd := msg.ProjectDir
		return m, func() tea.Msg {
			if err := workspace.SaveWorkspace(state, pd); err != nil {
				logging.Error("workspace save failed: %v", err)
			}
			return QuitFinalizeMsg{}
		}

	case detachMsg:
		if m.detachOnRelease {
			m.detach()
		}
		return m, nil

	case QuitFinalizeMsg:
		m.removeUnsavedTexts()
		m.closeAllTerminals()
		return m, tea.Quit

	case WorkspaceDiscoveryMsg:
		if m.workspacePickerVisible {
			if len(msg.Workspaces) == 0 {
				m.workspacePickerVisible = false
				m.notifications.Push(
					"No Workspaces Found",
					"No .termdesk-workspace.toml files found. Save a workspace first.",
					notification.Info,
				)
			} else {
				m.workspaceList = msg.Workspaces
				m.workspaceWindowCounts = msg.WindowCounts
			}
		}
		return m, nil

	case ResizeRedrawMsg:
		// Delayed repaint after terminal resize — terminal apps have had
		// time to respond to SIGWINCH and re-render their content.
		// Clear window cache and mark all terminals dirty so the next
		// View() re-snapshots the emulator with fresh content.
		for k := range m.windowCache {
			delete(m.windowCache, k)
		}
		for _, term := range m.terminals {
			term.MarkDirty()
		}
		return m, nil

	case ResizeSettleTickMsg:
		// Self-sustaining resize settle ticker. Keeps triggering View()
		// calls so terminal content updates as child apps respond to
		// SIGWINCH and redraw. Runs at 50ms intervals for ~1.2s after
		// the last resize event (same self-sustaining pattern as animations).
		if !m.lastWindowSizeAt.IsZero() && time.Since(m.lastWindowSizeAt) < resizeSettleDuration {
			// Still settling — invalidate caches and keep ticking.
			for k := range m.windowCache {
				delete(m.windowCache, k)
			}
			for _, term := range m.terminals {
				term.MarkDirty()
			}
			return m, tickResizeSettle()
		}
		// Resize settled — stop ticking. One final cache clear.
		m.resizeSettling = false
		for k := range m.windowCache {
			delete(m.windowCache, k)
		}
		for _, term := range m.terminals {
			term.MarkDirty()
		}
		return m, nil

	case WorkspaceAutoSaveMsg:
		// Auto-save based on configured interval
		interval := time.Duration(m.workspaceAutoSaveMin) * time.Minute
		if interval < time.Minute {
			interval = time.Minute // minimum 1 minute
		}
		// Two-phase approach to avoid blocking:
		// 1. Signal apps NOW (SIGUSR1) — fast, non-blocking
		// 2. Capture state NOW — picks up responses from the PREVIOUS cycle's signals
		// Since auto-save runs every 60s, apps have had plenty of time to respond.
		// Check if enough time has passed (use slightly less to ensure we don't miss)
		if m.workspaceAutoSave && time.Since(m.lastWorkspaceSave) >= interval-5*time.Second {
			m.signalAppsForCapture()
			projectDir := m.workspaceProjectDir()
			state := m.captureWorkspaceState()
			go func() {
				_ = workspace.SaveWorkspace(state, projectDir)
			}()
			m.lastWorkspaceSave = time.Now()
		}
		return m, tickWorkspaceAutoSave()

	case CleanupMsg:
		// Periodic cleanup of old notifications (keep last 20)
		// Clipboard is self-limiting via ring buffer
		m.notifications.Cleanup(20)
		return m, tickCleanup()

	case AnimationTickMsg:
		m.animTicking = false // Update() goes on while there are animations
		m.updateAnimations(msg.Time)
		return m, nil

	case CursorBlinkMsg:
		// Cursor blinking is now handled natively by tea.Cursor on the View.
		// No redraw needed — the terminal handles cursor blink itself.
		dirty = false
		return m, nil

	case launcher.ExecIndexReadyMsg:
		m.launcher.SetExecIndex([]string(msg))
		if m.launcher.Visible {
			m.launcher.RefreshResults()
		}
		return m, nil

	case WallpaperRestartMsg:
		if m.wallpaperMode == "program" && m.wallpaperTerminal == nil {
			m.launchWallpaperTerminal()
		}
		return m, nil
	case RestartMsg:
		cmd, err := m.restart(msg.Start)
		msg.Failed <- err
		return m, cmd
	case restartFailedMsg:
		if msg.err != nil {
			m.notifications.Push("Restart Failed", msg.err.Error(), notification.Error)
		}
		return m, nil
	case PtyClosedMsg:
		// What the user has typed before the program ended takes effect before that, or
		// another program would get it, or it would close the window.
		if m.pasteWaitsFor(msg.term) {
			m.typedEarly = append(m.typedEarly[1:], msg)
			return m.handleTypedEarly(nil)
		}
		// Wallpaper terminal — auto-restart if still in program mode.
		if msg.WindowID == wallpaperTermID {
			if msg.term != nil && m.wallpaperTerminal != nil && msg.term != m.wallpaperTerminal {
				return m, nil // the program that this one replaced
			}
			m.closeWallpaperTerminal()
			if m.wallpaperMode == "program" && m.wallpaperProgram != "" {
				return m, tea.Tick(time.Second, func(time.Time) tea.Msg { return WallpaperRestartMsg{} })
			}
			return m, nil
		}
		// Quake terminal — close and clean up. Next Ctrl+~ opens a fresh one.
		if msg.WindowID == quakeTermID {
			m.closeQuakeTerminal()
			return m, nil
		}
		// Termdesk closed the terminal itself, so its window is taken care of. When
		// it was the first pane, the ID belongs to the pane that is left by now.
		if msg.term != nil && msg.term.IsClosed() {
			return m, nil
		}
		if bg := m.backgroundWorkspaceOf(msg.term); bg != nil {
			bg.closed = append(bg.closed, msg)
			return m, nil
		}
		// Resolve pane ID redirects from split-to-single reverts.
		// When a split reverts to single terminal, the surviving terminal's
		// PTY reader goroutine still has the old pane ID. Redirect it to
		// the window ID so the regular handler can mark it as exited.
		if redirect, ok := m.paneRedirect[msg.WindowID]; ok {
			delete(m.paneRedirect, msg.WindowID)
			msg.WindowID = redirect
		}
		// PTY exited — for split panes, auto-close the pane rather than holding open.
		errStr := ""
		if msg.Err != nil {
			errStr = msg.Err.Error()
		}
		// Check if this is a split pane terminal
		if parentWin := m.windowForTerminal(msg.WindowID); parentWin != nil && parentWin.IsSplit() && parentWin.SplitRoot.FindLeaf(msg.WindowID) != nil {
			// Auto-close the split pane
			if msg.Err != nil && !strings.Contains(errStr, "input/output error") && errStr != "EOF" {
				m.notifications.Push("Pane exited", msg.Err.Error(), notification.Warning)
			}
			m.closePane(parentWin, msg.WindowID)
			return m, nil
		}
		// Skip notification for normal PTY teardown errors (input/output error
		// from /dev/ptmx is expected when the child process exits).
		if msg.Err != nil && !strings.Contains(errStr, "input/output error") && errStr != "EOF" {
			title := "Process exited"
			if w := m.wm.WindowByID(msg.WindowID); w != nil {
				title = w.Title
			}
			m.notifications.Push(title, msg.Err.Error(), notification.Warning)
		}
		if w := m.wm.WindowByID(msg.WindowID); w != nil && !m.isAnimatingClose(msg.WindowID) {
			// Mark window as exited — keep it open with buffer visible.
			// The terminal/emulator stays alive so the user can read the output.
			if !w.Exited {
				w.Exited = true
				w.Title = w.Title + " [exited]"
			}
			// Clean up copy mode if the exiting window owns it.
			// Check both direct window ID and pane-to-window redirects
			// (a split pane terminal that was reverted to single).
			if m.inputMode == ModeCopy && m.copySnapshot != nil {
				copyWin := m.copySnapshot.WindowID
				if copyWin == msg.WindowID || copyWin == w.ID {
					m.exitCopyMode()
					m.inputMode = ModeNormal
				}
			}
			return m, nil
		}
		// Window already animating close or gone — clean up
		w := m.wm.WindowByID(msg.WindowID)
		if w == nil {
			m.closeTerminal(msg.WindowID)
			return m, nil
		}
		m.closeWindow(w)
		return m, nil
	}

	return m, nil
}

func (m *Model) setScreenSize(width, height int) {
	m.width, m.height = width, height
	m.wm.SetBounds(width, height)
	m.menuBar.SetWidth(width)
	m.dock.SetWidth(width)
	m.launcher.SetRows(height - 8) // the list starts on row 8
	m.ready = true
}

// starting tells whether windows of the workspace or the project are still to come, or
// a paste waits for the prompt of a shell.
func (m *Model) starting() bool {
	return m.workspaceRestorePending || m.autoStartPending || len(m.typedEarly) > 0
}

// handleTypedEarly handles the input that has waited for them.
func (m Model) handleTypedEarly(cmd tea.Cmd) (tea.Model, tea.Cmd) {
	cmds := []tea.Cmd{cmd}
	early := m.typedEarly
	m.typedEarly = nil
	for _, msg := range early {
		next, cmd := m.Update(msg)
		m = next.(Model)
		cmds = append(cmds, cmd)
	}
	return m, tea.Batch(cmds...)
}

// appendCmd batches a new command with an existing one (which may be nil).
func appendCmd(existing tea.Cmd, cmd tea.Cmd) tea.Cmd {
	if existing != nil {
		return tea.Batch(existing, cmd)
	}
	return cmd
}

func (m Model) tickSystemStats() tea.Cmd {
	return tea.Tick(2*time.Second, func(t time.Time) tea.Msg {
		bat := widget.ReadBattery()
		usedGB, totalGB := widget.ReadMemoryInfo()
		return SystemStatsMsg{
			CPU:         widget.ReadCPUPercent(),
			MemGB:       usedGB,
			MemTotalGB:  totalGB,
			BatPct:      bat.Percent,
			BatCharging: bat.Charging,
			BatPresent:  bat.Present,
		}
	})
}
