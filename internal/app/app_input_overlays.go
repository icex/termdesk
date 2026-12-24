package app

import (
	"slices"
	"strings"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/icex/termdesk/internal/launcher"
	"github.com/icex/termdesk/internal/notification"
	"github.com/icex/termdesk/internal/settings"
	"github.com/icex/termdesk/internal/terminal"
	"github.com/icex/termdesk/pkg/geometry"
)

// handleDockNav handles keyboard navigation of the dock bar.
// Returns (model, cmd, handled). When handled=false, the key should be
// processed by normal-mode key handling.
func (m Model) handleDockNav(key string) (tea.Model, tea.Cmd, bool) {
	switch key {
	case "left", "h":
		idx := m.dock.HoverIndex - 1
		if idx < 0 {
			idx = m.dock.ItemCount() - 1
		}
		m.dock.SetHover(idx)
		if idx >= 0 && idx < len(m.dock.Items) {
			m.tooltipText = m.dock.Items[idx].TooltipText()
			m.tooltipX = m.dock.ItemCenterX(idx)
			m.tooltipY = m.height - 2
		}
		return m, nil, true
	case "right", "l":
		idx := m.dock.HoverIndex + 1
		if idx >= m.dock.ItemCount() {
			idx = 0
		}
		m.dock.SetHover(idx)
		if idx >= 0 && idx < len(m.dock.Items) {
			m.tooltipText = m.dock.Items[idx].TooltipText()
			m.tooltipX = m.dock.ItemCenterX(idx)
			m.tooltipY = m.height - 2
		}
		return m, nil, true
	case "enter", "space":
		m.tooltipText = ""
		ret, cmd := m.activateDockItem(m.dock.HoverIndex)
		return ret, cmd, true
	case "tab":
		ret, cmd := m.tabCycleForward()
		return ret, cmd, true
	case "shift+tab":
		ret, cmd := m.tabCycleBackward()
		return ret, cmd, true
	case "esc", "escape", ".", "up", "k":
		m.dockFocused = false
		m.dock.SetHover(-1)
		m.tooltipText = ""
		return m, nil, true
	}
	// Unrecognized key — exit dock focus and let normal-mode handling process it
	m.dockFocused = false
	m.dock.SetHover(-1)
	m.tooltipText = ""
	return m, nil, false
}

// handleMenuBarFocusNav handles keyboard navigation when the menu bar has Tab focus.
// Returns (model, cmd, handled). When handled=false, the key should be
// processed by normal-mode key handling.
func (m Model) handleMenuBarFocusNav(key string) (tea.Model, tea.Cmd, bool) {
	switch key {
	case "left", "h":
		m.menuBarFocusIdx--
		if m.menuBarFocusIdx < 0 {
			m.menuBarFocusIdx = len(m.menuBar.Menus) - 1
		}
		m.menuBar.FocusIndex = m.menuBarFocusIdx
		return m, nil, true
	case "right", "l":
		m.menuBarFocusIdx++
		if m.menuBarFocusIdx >= len(m.menuBar.Menus) {
			m.menuBarFocusIdx = 0
		}
		m.menuBar.FocusIndex = m.menuBarFocusIdx
		return m, nil, true
	case "enter", "space", "down", "j":
		// Open the dropdown for the focused menu label
		m.menuBarFocused = false
		m.menuBar.FocusIndex = -1
		m.menuBar.OpenMenu(m.menuBarFocusIdx)
		return m, nil, true
	case "tab":
		m.menuBar.FocusIndex = -1
		ret, cmd := m.tabCycleForward()
		return ret, cmd, true
	case "shift+tab":
		m.menuBar.FocusIndex = -1
		ret, cmd := m.tabCycleBackward()
		return ret, cmd, true
	case "esc", "escape":
		m.menuBarFocused = false
		m.menuBar.FocusIndex = -1
		return m, nil, true
	}
	// Unrecognized key — exit menu bar focus and let normal-mode handle it
	m.menuBarFocused = false
	m.menuBar.FocusIndex = -1
	return m, nil, false
}

// activateDockItem launches or restores the dock item at the given index.
func (m Model) activateDockItem(idx int) (tea.Model, tea.Cmd) {
	if idx < 0 || idx >= len(m.dock.Items) {
		return m, nil
	}
	item := m.dock.Items[idx]
	m.dockFocused = false
	m.dock.SetHover(-1)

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
		return m, nil
	case "minimized":
		// Restore the minimized window
		if w := m.wm.WindowByID(item.WindowID); w != nil {
			m.restoreMinimizedWindow(w)
		}
		return m, nil
	case "running":
		// Toggle minimize/focus for running windows
		if w := m.wm.WindowByID(item.WindowID); w != nil {
			// If the window is already focused, minimize it
			if m.wm.FocusedWindow() != nil && m.wm.FocusedWindow().ID == w.ID {
				m.minimizeWindow(w)
				return m, nil
			}
			// Otherwise, focus the window
			m.wm.FocusWindow(w.ID)
			m.inputMode = ModeTerminal
		}
		return m, nil
	default:
		// Launch the app (focus existing if already running)
		if item.Command != "" {
			return m.focusOrLaunchApp(item.Command)
		}
	}
	return m, nil
}

func (m Model) handleCopyModeKey(msg tea.KeyPressMsg, key string) (tea.Model, tea.Cmd) {
	// Accumulated tea.Cmd for OSC 52 clipboard writes that yank/copy paths queue
	// up; returned at the end so the sequence is serialized with BT's frame output.
	var clipCmd tea.Cmd

	snap := m.copySnapshot
	if snap == nil {
		m.exitCopyMode()
		return m, nil
	}
	contentH := m.terminalArea(snap.WindowID).Height
	if m.copySearchActive {
		switch key {
		case "esc", "escape":
			m.copySearchActive = false
			m.copySearchQuery = ""
			m.copySearchDir = 0
			m.copySearchMatchCount = 0
			m.copySearchMatchIdx = 0
			return m, nil
		case "enter":
			m.copySearchActive = false
			return m, nil
		case "backspace":
			if m.copySearchQuery != "" {
				runes := []rune(m.copySearchQuery)
				m.copySearchQuery = string(runes[:len(runes)-1])
			}
			m.applyCopySearch(m.copySearchDir, m.copySearchFrom)
			return m, nil
		default:
			k := tea.Key(msg)
			if k.Text != "" {
				for _, ch := range k.Text {
					m.copySearchQuery += string(ch)
				}
			}
			m.applyCopySearch(m.copySearchDir, m.copySearchFrom)
			return m, nil
		}
	}
	if key == m.keybindings.Prefix {
		m.prefixPending = true
		return m, nil
	}
	if key == "/" || key == "?" {
		dir := 1
		if key == "?" {
			dir = -1
		}
		m.startCopySearch(dir)
		m.copyCount = 0
		m.copyLastKey = ""
		return m, nil
	}
	if len(key) == 1 && key[0] >= '0' && key[0] <= '9' && (key != "0" || m.copyCount > 0) {
		// The limit is more than the history has lines, and each step takes time.
		m.copyCount = min(m.copyCount*10+int(key[0]-'0'), 100_000)
		return m, nil
	}
	if key != "g" {
		m.copyLastKey = ""
	}
	maxScroll := snap.ScrollbackLen()
	totalLines := maxScroll + snap.Height

	setCursorPos := func(x, y int) {
		y = max(min(y, totalLines-1), 0)
		x = max(min(x, snap.Width-1), 0)
		m.copyCursorX = charColumn(snap.Line(y), x)
		m.copyCursorY = y
		if m.selActive {
			m.selEnd.X = m.copyCursorX
			m.selEnd.Y = y
		}
		m.ensureCursorVisible(maxScroll, contentH, maxScroll)
	}

	// moveCursor moves the copy cursor and keeps the viewport following it.
	moveCursor := func(dx, dy int) {
		x, cells := m.copyCursorX, snap.Line(m.copyCursorY)
		for ; dx > 0; dx-- {
			for x++; x < len(cells) && cells[x].Width == 0; x++ {
				// skip the second half of a wide character
			}
		}
		for ; dx < 0; dx++ {
			x = charColumn(cells, x-1)
		}
		setCursorPos(x, m.copyCursorY+dy)
	}

	switch key {
	case "esc", "escape":
		m.copyCount = 0
		m.copyLastKey = ""
		m.copySearchActive = false
		m.copySearchQuery = ""
		m.copySearchDir = 0
		if m.selActive {
			m.selActive = false
		} else {
			m.exitCopyMode()
		}
	case "q":
		m.exitCopyMode()
		m.inputMode = ModeNormal
	case "i":
		m.exitCopyMode()
		m.inputMode = ModeTerminal
	case "v":
		m.copyCount = 0
		m.copyLastKey = ""
		// Toggle visual selection mode
		if m.selActive {
			m.selActive = false
		} else {
			m.selActive = true
			// Start selection at cursor position
			m.selStart = geometry.Point{X: m.copyCursorX, Y: m.copyCursorY}
			m.selEnd = m.selStart
		}
	case "y", "enter":
		m.copyCount = 0
		m.copyLastKey = ""
		// Yank selected text (if any) and exit copy mode. Without this exit, the
		// snapshot is nil but inputMode stays ModeCopy — keyboard appears dead.
		clipCmd = m.copySelection()
		m.exitCopyMode()
		m.inputMode = ModeTerminal
	case "p":
		// Paste: if selection is active, yank it first (so y+p is one keystroke).
		// Then exit copy mode and write the most-recent clipboard entry into the
		// focused terminal.
		m.copyCount = 0
		m.copyLastKey = ""
		clipCmd = m.copySelection()
		pasteText := m.clipboard.Paste()
		m.exitCopyMode()
		m.inputMode = ModeTerminal
		if pasteText != "" {
			snap.term.Paste(pasteText)
		}
	case "up", "k":
		step := 1
		if m.copyCount > 0 {
			step = m.copyCount
		}
		m.copyCount = 0
		m.copyLastKey = ""
		moveCursor(0, -step)
	case "down", "j":
		step := 1
		if m.copyCount > 0 {
			step = m.copyCount
		}
		m.copyCount = 0
		m.copyLastKey = ""
		moveCursor(0, step)
	case "left", "h":
		step := 1
		if m.copyCount > 0 {
			step = m.copyCount
		}
		m.copyCount = 0
		m.copyLastKey = ""
		moveCursor(-step, 0)
	case "right", "l":
		step := 1
		if m.copyCount > 0 {
			step = m.copyCount
		}
		m.copyCount = 0
		m.copyLastKey = ""
		moveCursor(step, 0)
	case "pgup":
		page := contentH
		if m.copyCount > 0 {
			page *= m.copyCount
		}
		m.copyCount = 0
		m.copyLastKey = ""
		moveCursor(0, -page)
	case "pgdown":
		page := contentH
		if m.copyCount > 0 {
			page *= m.copyCount
		}
		m.copyCount = 0
		m.copyLastKey = ""
		moveCursor(0, page)
	case "home", "g":
		if key == "g" {
			if m.copyLastKey != "g" {
				m.copyLastKey = "g"
				m.copyCount = 0
				return m, nil
			}
			m.copyLastKey = ""
		}
		m.copyCount = 0
		setCursorPos(0, 0)
	case "end", "G", "shift+g":
		m.copyCount = 0
		m.copyLastKey = ""
		setCursorPos(snap.Width-1, totalLines-1)

	// --- Halfpage scroll (Ctrl+U / Ctrl+D) ---
	case "ctrl+u":
		half := contentH / 2
		if half < 1 {
			half = 1
		}
		if m.copyCount > 0 {
			half *= m.copyCount
		}
		m.copyCount = 0
		m.copyLastKey = ""
		moveCursor(0, -half)
	case "ctrl+d":
		half := contentH / 2
		if half < 1 {
			half = 1
		}
		if m.copyCount > 0 {
			half *= m.copyCount
		}
		m.copyCount = 0
		m.copyLastKey = ""
		moveCursor(0, half)

	// --- Line start (0) ---
	case "0":
		m.copyLastKey = ""
		setCursorPos(0, m.copyCursorY)

	// --- Back to indentation (^) ---
	case "^", "shift+6": // ^ key
		m.copyCount = 0
		m.copyLastKey = ""
		lines := collectTerminalLines(nil, snap)
		if m.copyCursorY >= 0 && m.copyCursorY < len(lines) {
			line := lines[m.copyCursorY]
			col := 0
			for _, r := range line {
				if r != ' ' && r != '\t' {
					break
				}
				col++
			}
			setCursorPos(col, m.copyCursorY)
		}

	// --- End of line ($) ---
	case "$", "shift+4": // $ key
		m.copyCount = 0
		m.copyLastKey = ""
		cells := snap.Line(m.copyCursorY)
		end := utf8.RuneCountInString(cellsToString(cells)) - 1
		setCursorPos(textColumn(cells, max(end, 0)), m.copyCursorY)

	// --- Paragraph navigation ({/}) ---
	case "{", "shift+[": // { — previous paragraph
		m.copyCount = 0
		m.copyLastKey = ""
		lines := collectTerminalLines(nil, snap)
		if len(lines) > 0 {
			y := m.copyCursorY - 1
			for y > 0 && strings.TrimSpace(lines[y]) == "" {
				y--
			}
			for y > 0 && strings.TrimSpace(lines[y]) != "" {
				y--
			}
			if y < 0 {
				y = 0
			}
			setCursorPos(0, y)
		}
	case "}", "shift+]": // } — next paragraph
		m.copyCount = 0
		m.copyLastKey = ""
		lines := collectTerminalLines(nil, snap)
		if len(lines) > 0 {
			y := m.copyCursorY + 1
			for y < len(lines) && strings.TrimSpace(lines[y]) != "" {
				y++
			}
			for y < len(lines) && strings.TrimSpace(lines[y]) == "" {
				y++
			}
			if y >= len(lines) {
				y = len(lines) - 1
			}
			setCursorPos(0, y)
		}

	// --- Matching bracket (%) ---
	case "%", "shift+5": // % key
		m.copyCount = 0
		m.copyLastKey = ""
		lines := collectTerminalLines(nil, snap)
		if m.copyCursorY >= 0 && m.copyCursorY < len(lines) {
			newY, newX := findMatchingBracket(lines, m.copyCursorY, textIndex(snap.Line(m.copyCursorY), m.copyCursorX))
			if newY >= 0 {
				setCursorPos(textColumn(snap.Line(newY), newX), newY)
			}
		}

	// --- Other end (o) — toggle between start/end of selection ---
	case "o":
		m.copyCount = 0
		m.copyLastKey = ""
		if m.selActive {
			m.selStart, m.selEnd = m.selEnd, m.selStart
			m.copyCursorX = m.selEnd.X
			m.copyCursorY = m.selEnd.Y
			m.ensureCursorVisible(maxScroll, contentH, maxScroll)
		}

	// --- Search next/prev (n/N) ---
	case "n":
		m.copyCount = 0
		m.copyLastKey = ""
		if m.copySearchQuery != "" {
			m.applyCopySearch(m.copySearchDir, m.copyCursorY+m.copySearchDir)
		}
	case "N", "shift+n":
		m.copyCount = 0
		m.copyLastKey = ""
		if m.copySearchQuery != "" {
			m.applyCopySearch(-m.copySearchDir, m.copyCursorY-m.copySearchDir)
		}

	// --- Copy line (Y) ---
	case "Y", "shift+y":
		m.copyCount = 0
		m.copyLastKey = ""
		lines := collectTerminalLines(nil, snap)
		lineIdx := m.copyCursorY
		if lineIdx >= 0 && lineIdx < len(lines) {
			text := strings.TrimRight(lines[lineIdx], " ")
			if text != "" {
				clipCmd = osc52SetCmd(text)
				m.clipboard.Copy(text)
			}
		}

	// --- Append selection (A) ---
	case "A", "shift+a":
		m.copyCount = 0
		m.copyLastKey = ""
		if m.selActive {
			if text := extractSelTextWithSnapshot(snap.term, snap, m.selStart, m.selEnd); text != "" {
				m.clipboard.Append(text)
				clipCmd = osc52SetCmd(m.clipboard.Paste())
			}
		}

	// --- Word motions (w/b/e) — cross line boundaries like vim/tmux ---
	case "w":
		m.copyCount = 0
		m.copyLastKey = ""
		lines := collectTerminalLines(nil, snap)
		y, x := m.copyCursorY, textIndex(snap.Line(m.copyCursorY), m.copyCursorX)
		if y >= 0 && y < len(lines) {
			runes := []rune(lines[y])
			// Skip current word
			for x < len(runes) && !isWordSep(runes[x]) {
				x++
			}
			// Skip separators
			for x < len(runes) && isWordSep(runes[x]) {
				x++
			}
			// If we hit end of line, wrap to next line's first word
			for x >= len(runes) && y+1 < len(lines) {
				y++
				runes = []rune(lines[y])
				x = 0
				// Skip leading separators on new line
				for x < len(runes) && isWordSep(runes[x]) {
					x++
				}
				if x < len(runes) {
					break
				}
			}
			if x >= len(runes) && len(runes) > 0 {
				x = len(runes) - 1
			}
			if x < 0 {
				x = 0
			}
			setCursorPos(textColumn(snap.Line(y), x), y)
		}
	case "b":
		m.copyCount = 0
		m.copyLastKey = ""
		lines := collectTerminalLines(nil, snap)
		y, x := m.copyCursorY, textIndex(snap.Line(m.copyCursorY), m.copyCursorX)
		if y >= 0 && y < len(lines) {
			x--
			// If we went before line start, wrap to previous line
			for x < 0 && y > 0 {
				y--
				runes := []rune(lines[y])
				x = len(runes) - 1
				// Skip trailing separators
				for x >= 0 && isWordSep(runes[x]) {
					x--
				}
				if x >= 0 {
					break
				}
			}
			if x < 0 {
				x = 0
			}
			runes := []rune(lines[y])
			if len(runes) > 0 && x < len(runes) {
				// Skip separators backward
				for x > 0 && isWordSep(runes[x]) {
					x--
				}
				// Skip word chars backward to find start
				for x > 0 && !isWordSep(runes[x-1]) {
					x--
				}
			}
			setCursorPos(textColumn(snap.Line(y), x), y)
		}
	case "e":
		m.copyCount = 0
		m.copyLastKey = ""
		lines := collectTerminalLines(nil, snap)
		y, x := m.copyCursorY, textIndex(snap.Line(m.copyCursorY), m.copyCursorX)
		if y >= 0 && y < len(lines) {
			x++
			runes := []rune(lines[y])
			// If we hit end of line, wrap to next line
			for x >= len(runes) && y+1 < len(lines) {
				y++
				runes = []rune(lines[y])
				x = 0
			}
			if x < len(runes) {
				// Skip separators forward
				for x < len(runes) && isWordSep(runes[x]) {
					x++
				}
				// If skipping separators hit end of line, wrap
				for x >= len(runes) && y+1 < len(lines) {
					y++
					runes = []rune(lines[y])
					x = 0
					for x < len(runes) && isWordSep(runes[x]) {
						x++
					}
				}
				// Move to end of word
				for x < len(runes)-1 && !isWordSep(runes[x+1]) {
					x++
				}
			}
			if x < 0 {
				x = 0
			}
			if x >= len(runes) && len(runes) > 0 {
				x = len(runes) - 1
			}
			setCursorPos(textColumn(snap.Line(y), x), y)
		}
	}
	return m, clipCmd
}

// isWordSep returns true if the rune is a word separator.
func isWordSep(r rune) bool {
	return r == ' ' || r == '\t' || r == '.' || r == ',' || r == ';' || r == ':' ||
		r == '(' || r == ')' || r == '[' || r == ']' || r == '{' || r == '}' ||
		r == '<' || r == '>' || r == '"' || r == '\'' || r == '`' || r == '/' ||
		r == '\\' || r == '|' || r == '!' || r == '@' || r == '#' || r == '$' ||
		r == '%' || r == '^' || r == '&' || r == '*' || r == '-' || r == '=' ||
		r == '+' || r == '~'
}

// findMatchingBracket finds the matching bracket for the character at (y, x).
func findMatchingBracket(lines []string, y, x int) (int, int) {
	if y < 0 || y >= len(lines) {
		return -1, -1
	}
	runes := []rune(lines[y])
	if x < 0 || x >= len(runes) {
		return -1, -1
	}
	ch := runes[x]
	var match rune
	dir := 1
	switch ch {
	case '(':
		match = ')'
	case ')':
		match, dir = '(', -1
	case '[':
		match = ']'
	case ']':
		match, dir = '[', -1
	case '{':
		match = '}'
	case '}':
		match, dir = '{', -1
	case '<':
		match = '>'
	case '>':
		match, dir = '<', -1
	default:
		return -1, -1
	}
	depth := 1
	cy, cx := y, x
	for {
		cx += dir
		for cx < 0 || (cy < len(lines) && cx >= len([]rune(lines[cy]))) {
			cy += dir
			if cy < 0 || cy >= len(lines) {
				return -1, -1
			}
			if dir > 0 {
				cx = 0
			} else {
				cx = len([]rune(lines[cy])) - 1
			}
		}
		if cy < 0 || cy >= len(lines) {
			return -1, -1
		}
		r := []rune(lines[cy])[cx]
		if r == ch {
			depth++
		} else if r == match {
			depth--
			if depth == 0 {
				return cy, cx
			}
		}
	}
}

// startCopySearch opens the search prompt of copy mode.
func (m *Model) startCopySearch(dir int) {
	m.copySearchActive = true
	m.copySearchQuery = ""
	m.copySearchDir = dir
	m.copySearchFrom = m.copyCursorY
	m.copySearchMatchCount = 0
	m.copySearchMatchIdx = 0
}

// copySearchText returns what a search compares. It has as many runes as the
// text, but maybe not as many bytes.
func copySearchText(text string) string { return strings.ToLower(text) }

// applyCopySearch moves to the first line with a match in a direction,
// starting with the line from, and goes on at the other end if there is none.
func (m *Model) applyCopySearch(dir, from int) {
	snap := m.copySnapshot
	q := copySearchText(m.copySearchQuery)
	m.copySearchMatchCount = 0
	m.copySearchMatchIdx = 0
	if snap == nil || q == "" {
		return
	}

	var matches []int
	for y, line := range collectTerminalLines(nil, snap) {
		if strings.Contains(copySearchText(line), q) {
			matches = append(matches, y)
		}
	}
	if len(matches) == 0 {
		return
	}
	m.copySearchMatchCount = len(matches)

	idx, onLine := slices.BinarySearch(matches, from)
	if dir < 0 && !onLine {
		idx--
	}
	idx = (idx + len(matches)) % len(matches) // wrap
	m.copySearchMatchIdx = idx

	found := matches[idx]
	cells := snap.Line(found)
	text := copySearchText(cellsToString(cells))
	m.copyCursorX = textColumn(cells, utf8.RuneCountInString(text[:strings.Index(text, q)]))
	m.copyCursorY = found
	if m.selActive {
		m.selEnd.X = m.copyCursorX
		m.selEnd.Y = m.copyCursorY
	}
	m.scrollOffset = max(snap.ScrollbackLen()-found, 0)
}

func collectTerminalLines(term *terminal.Terminal, snap *CopySnapshot) []string {
	if snap == nil {
		snap = captureCopySnapshot("", term)
	}
	lines := make([]string, snap.ScrollbackLen()+snap.Height)
	for y := range lines {
		lines[y] = cellsToString(snap.Line(y))
	}
	return lines
}

func cellsToString(cells []terminal.ScreenCell) string {
	if len(cells) == 0 {
		return ""
	}
	var sb strings.Builder
	for _, cell := range cells {
		w := int(cell.Width)
		if w == 0 {
			continue
		}
		if cell.Content == "" {
			sb.WriteByte(' ')
		} else {
			sb.WriteString(cell.Content)
		}
	}
	return strings.TrimRight(sb.String(), " ")
}

func (m Model) handleClipboardKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "esc", "escape", "y":
		m.clipboard.HideHistory()
	case "up", "k":
		m.clipboard.MoveSelection(-1)
	case "down", "j":
		m.clipboard.MoveSelection(1)
	case "d", "delete":
		// Delete the selected clipboard entry
		items := m.clipboard.HistoryItems()
		if m.clipboard.SelectedIdx >= 0 && m.clipboard.SelectedIdx < len(items) {
			m.clipboard.DeleteItem(m.clipboard.SelectedIdx)
			// Adjust selection if necessary
			if m.clipboard.SelectedIdx >= m.clipboard.Len() && m.clipboard.Len() > 0 {
				m.clipboard.SelectedIdx = m.clipboard.Len() - 1
			}
		}
	case "v":
		text := m.clipboard.PasteSelected()
		if text != "" {
			m.clipboard.HideHistory()
			return m, m.openClipboardViewer(text)
		}
	case "n":
		items := m.clipboard.HistoryItems()
		if m.clipboard.SelectedIdx >= 0 && m.clipboard.SelectedIdx < len(items) {
			initial := []rune(m.clipboard.SelectedName())
			m.bufferNameDialog = &BufferNameDialog{
				Text:   initial,
				Cursor: len(initial),
			}
		}
	case "N":
		m.clipboard.SetSelectedName(m.clipboard.SelectedIdx, "")
	case "enter", "space":
		text := m.clipboard.PasteSelected()
		if text != "" {
			if term := m.pasteTarget(); term != nil {
				term.Paste(text)
			}
		}
		m.clipboard.HideHistory()
		m.inputMode = ModeTerminal
	}
	return m, nil
}

func (m Model) handleNotificationCenterKey(key string) (tea.Model, tea.Cmd) {
	items := m.notifications.HistoryItems()
	switch key {
	case "esc", "escape", "b":
		m.notifications.HideCenter()
	case "up", "k":
		m.notifications.MoveCenterSelection(-1)
	case "down", "j":
		m.notifications.MoveCenterSelection(1)
	case "d":
		if len(items) > 0 && m.notifications.CenterIndex() < len(items) {
			m.notifications.DeleteFromHistory(items[m.notifications.CenterIndex()].ID)
		}
	case "D":
		m.notifications.ClearHistory()
	}
	return m, nil
}

func (m Model) handleTourKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "esc", "escape":
		m.tour.Skip()
		m.saveTourCompleted()
	case "enter", "space", "right":
		if !m.tour.Next() {
			m.saveTourCompleted()
		}
	}
	return m, nil
}

func (m Model) handleContextMenuKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "esc", "escape":
		m.contextMenu.Hide()
	case "up", "k":
		m.contextMenu.MoveHover(-1)
	case "down", "j":
		m.contextMenu.MoveHover(1)
	case "enter", "space":
		action := m.contextMenu.SelectedAction()
		m.contextMenu.Hide()
		if action != "" {
			return m.executeMenuAction(action)
		}
	}
	return m, nil
}

func (m Model) handleSettingsKey(msg tea.KeyPressMsg, key string) (tea.Model, tea.Cmd) {
	// Text editing mode: most keys go to text buffer
	if m.settings.TextEditing {
		apply := false
		switch key {
		case "esc", "escape":
			m.settings.CancelTextEdit()
		case "enter":
			m.settings.CommitTextEdit()
			apply = true
		case "backspace":
			m.settings.TextBackspace()
		case "delete":
			m.settings.TextDelete()
		case "left":
			m.settings.TextMoveCursor(-1)
		case "right":
			m.settings.TextMoveCursor(1)
		default:
			m.settings.TextInsert(msg.Text)
		}
		if apply {
			m.applySettings()
		}
		return m, nil
	}

	apply := false
	switch key {
	case "esc", "escape", ",":
		apply = true
		m.settings.Hide()
	case "tab":
		m.settings.NextTab()
	case "shift+tab":
		m.settings.PrevTab()
	case "up", "k":
		m.settings.PrevItem()
	case "down", "j":
		m.settings.NextItem()
	case "enter", "space":
		item := m.settings.CurrentItem()
		if item == nil {
			break
		}
		switch item.Type {
		case settings.TypeToggle:
			m.settings.Toggle()
			apply = true
		case settings.TypeText:
			m.settings.StartTextEdit()
		}
	case "left", "h":
		item := m.settings.CurrentItem()
		if item != nil && item.Type == settings.TypeText && len(item.Choices) > 0 {
			m.settings.CycleText(-1)
		} else {
			m.settings.CycleChoice(-1)
		}
		apply = true
	case "right", "l":
		item := m.settings.CurrentItem()
		if item != nil && item.Type == settings.TypeText && len(item.Choices) > 0 {
			m.settings.CycleText(1)
		} else {
			m.settings.CycleChoice(1)
		}
		apply = true
	}

	if apply {
		m.applySettings()
	}
	return m, nil
}

func (m Model) handleLauncherKey(msg tea.KeyPressMsg, key string) (tea.Model, tea.Cmd) {
	switch key {
	case "ctrl+c", "ctrl+q":
		m.launcher.Hide()
		m.confirmClose = &ConfirmDialog{Title: "Quit termdesk?", IsQuit: true}
		return m, nil
	case "esc", "escape", "ctrl+space", "ctrl+/":
		m.launcher.Hide()
		return m, nil
	case "up":
		m.launcher.MoveSelection(-1)
	case "down":
		m.launcher.MoveSelection(1)
	case "ctrl+up":
		m.launcher.PrevQuery()
	case "ctrl+down":
		m.launcher.NextQuery()
	case "tab":
		m.launcher.CompleteFromSelected()
	case "backspace":
		m.launcher.Backspace()
	case "ctrl+p":
		if m.launcher.ToggleFavorite() {
			m.notifications.Push("Favorited", m.launcher.SelectedEntry().Name, notification.Info)
		}
		m.saveLauncherState()
		return m, nil
	case "enter":
		query := m.launcher.Query
		entry := m.launcher.SelectedEntry()
		m.launcher.RecordQuery(query)
		m.launcher.Hide()
		// Query has args (spaces) → run as literal command line, unless the
		// name of the selected app starts with it ("System Monitor").
		typed := strings.ToLower(strings.TrimSpace(query))
		isName := entry != nil && strings.HasPrefix(strings.ToLower(entry.Name), typed)
		if strings.Contains(typed, " ") && !isName {
			return m.launchCommandLine(query)
		}
		if entry != nil && entry.Source == "registry" {
			return m.launchAppFromRegistry(entry.Command)
		}
		if entry != nil && entry.Source == "exec" {
			return m.launchExecEntry(entry.Command, nil)
		}
		if strings.TrimSpace(query) != "" {
			return m.launchCommandLine(query)
		}
	default:
		// Type printable characters into the search
		k := tea.Key(msg)
		if k.Text != "" {
			for _, ch := range k.Text {
				m.launcher.TypeChar(ch)
			}
		}
	}
	return m, nil
}

func (m Model) handleMenuKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "esc", "escape", "f10":
		if m.menuBar.InSubMenu {
			m.menuBar.ExitSubMenu()
		} else {
			m.menuBar.CloseMenu()
		}
	case "up":
		m.menuBar.MoveHover(-1)
	case "down":
		m.menuBar.MoveHover(1)
	case "left":
		if m.menuBar.InSubMenu {
			m.menuBar.ExitSubMenu()
		} else {
			m.menuBar.MoveMenu(-1)
		}
	case "right":
		if !m.menuBar.InSubMenu && m.menuBar.HasSubMenu() {
			m.menuBar.EnterSubMenu()
		} else if !m.menuBar.InSubMenu {
			m.menuBar.MoveMenu(1)
		}
	case "enter", "space":
		if !m.menuBar.InSubMenu && m.menuBar.HasSubMenu() {
			m.menuBar.EnterSubMenu()
		} else {
			action := m.menuBar.SelectedAction()
			m.menuBar.CloseMenu()
			return m.executeMenuAction(action)
		}
	}
	return m, nil
}
