package app

import (
	"fmt"
	"image/color"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/icex/termdesk/internal/config"
	"github.com/icex/termdesk/internal/terminal"
	"github.com/icex/termdesk/internal/textwidth"
	"github.com/icex/termdesk/internal/window"
	"github.com/icex/termdesk/pkg/geometry"
)

// contentThemeCache memoizes parsed override themes by name. Built-in themes
// never mutate, so the cache is safe to hold forever. Unused entries are cheap.
var contentThemeCache sync.Map // map[string]*config.Theme

// globalContentThemeName holds the user-configured default terminal content
// theme (UserConfig.TerminalTheme). Empty string means "follow the UI theme".
// Written only from the BT main goroutine via SetGlobalContentThemeName;
// read from render and Update paths on that same goroutine.
var globalContentThemeName string

// SetGlobalContentThemeName updates the package-global default content theme
// applied to windows that have no per-window ThemeOverride. Called at app
// init and whenever the user changes the "Terminal Theme" setting.
func SetGlobalContentThemeName(name string) {
	globalContentThemeName = name
}

// effectiveContentThemeName returns the theme name that should drive this
// window's content colors, or "" when the global UI theme should be used
// unchanged. Priority: per-window override > global TerminalTheme > UI theme.
func effectiveContentThemeName(w *window.Window) string {
	if w != nil && w.ThemeOverride != "" {
		return w.ThemeOverride
	}
	return globalContentThemeName
}

// contentThemeFor returns the theme whose DefaultFg/ContentBg/ANSIPalette
// should apply to this window's terminal content. Falls back to the global
// UI theme when no override applies. The returned theme always has
// ParseColors() called.
func contentThemeFor(w *window.Window, global config.Theme) config.Theme {
	name := effectiveContentThemeName(w)
	if name == "" {
		return global
	}
	if v, ok := contentThemeCache.Load(name); ok {
		return *(v.(*config.Theme))
	}
	t := config.GetTheme(name)
	t.ParseColors()
	contentThemeCache.Store(name, &t)
	return t
}

// paletteOverrideFor returns the 16-color palette to remap BasicColor/low
// IndexedColor cells through, or nil if the window inherits the global UI
// theme verbatim. When nil is returned, renderTerminalContent skips remapping
// and lets the host terminal apply its own palette.
func paletteOverrideFor(w *window.Window, global config.Theme) *[16]color.Color {
	// Theme selection (global Terminal Theme or per-window override) only
	// changes default fg/bg and window chrome — cells colored with ANSI
	// basics are left alone so the host terminal keeps painting them from
	// its own palette. Forcing the theme's pastel RGB palette over ANSI
	// cells makes content look faded vs. the host's native colors, which
	// is almost never what the user wants when picking a theme.
	return nil
}

// remapPaletteColor translates an ANSI 16-color palette index to the override
// palette's RGB value. Non-palette colors (nil, truecolor, indexed ≥ 16) are
// returned unchanged.
func remapPaletteColor(c color.Color, palette *[16]color.Color) color.Color {
	if c == nil || palette == nil {
		return c
	}
	idx, ok := ansiPaletteIndex(c)
	if !ok || idx < 0 || idx >= 16 {
		return c
	}
	if mapped := palette[idx]; mapped != nil {
		return mapped
	}
	return c
}

// RenderWindow draws a single window (border + title bar + content) into the buffer.
// showCursor controls whether the terminal cursor is rendered (false = blink-off phase).
// scrollOffset > 0 shows scrollback lines in Copy mode.
func RenderWindow(buf *Buffer, w *window.Window, theme config.Theme, term *terminal.Terminal, showCursor bool, scrollOffset int, hoverZone window.HitZone) {
	renderWindowChrome(buf, w, theme, hoverZone)
	renderWindowTerminalContent(buf, w, theme, term, showCursor, scrollOffset)
	if w.Exited {
		renderExitedOverlay(buf, w, theme)
	}
}

// renderWindowChrome draws window border, title bar, and content background.
func renderWindowChrome(buf *Buffer, w *window.Window, theme config.Theme, hoverZone window.HitZone) {
	if !w.Visible || w.Minimized {
		return
	}

	r := w.Rect
	if r.Width < 3 || r.Height < 3 {
		return
	}

	c := theme.C()

	topLeft := theme.BorderTopLeft
	topRight := theme.BorderTopRight
	bottomLeft := theme.BorderBottomLeft
	bottomRight := theme.BorderBottomRight

	// Pick pre-parsed colors based on focus state
	borderFg := c.InactiveBorderFg
	borderBg := c.InactiveBorderBg
	titleFg := c.InactiveTitleFg
	titleBg := c.InactiveTitleBg
	if w.Stuck || w.Exited {
		// Stuck or exited terminal — red border and title to signal unresponsive/dead process
		stuckRed := color.RGBA{R: 220, G: 50, B: 50, A: 255}
		borderFg = stuckRed
		titleFg = stuckRed
		titleBg = c.InactiveTitleBg
	} else if w.Focused {
		borderFg = c.ActiveBorderFg
		borderBg = c.ActiveBorderBg
		titleFg = c.ActiveTitleFg
		titleBg = c.ActiveTitleBg
	} else if w.HasNotification {
		borderFg = c.NotificationFg
		borderBg = c.NotificationBg
	}

	// Fill content area with spaces (clear background)
	contentRect := w.ContentRect()
	contentBg := c.ContentBg
	if contentBg == nil {
		contentBg = borderBg
	}
	buf.FillRectC(contentRect, ' ', borderFg, contentBg)

	tbh := w.TitleBarHeight
	if tbh < 1 {
		tbh = 1
	}

	maximized := w.IsMaximized()

	// Draw title bar rows
	for row := 0; row < tbh; row++ {
		ty := r.Y + row
		if maximized {
			// Maximized: no corner chars, fill entire width with title bar background
			for x := r.X; x < r.Right(); x++ {
				if row == 0 {
					buf.SetCell(x, ty, theme.BorderHorizontal, borderFg, titleBg, 0)
				} else {
					buf.SetCell(x, ty, ' ', titleFg, titleBg, 0)
				}
			}
		} else if row == 0 {
			buf.SetCell(r.X, ty, topLeft, borderFg, titleBg, 0)
			for x := r.X + 1; x < r.Right()-1; x++ {
				buf.SetCell(x, ty, theme.BorderHorizontal, borderFg, titleBg, 0)
			}
			buf.SetCell(r.Right()-1, ty, topRight, borderFg, titleBg, 0)
		} else {
			buf.SetCell(r.X, ty, theme.BorderVertical, borderFg, titleBg, 0)
			for x := r.X + 1; x < r.Right()-1; x++ {
				buf.SetCell(x, ty, ' ', titleFg, titleBg, 0)
			}
			buf.SetCell(r.Right()-1, ty, theme.BorderVertical, borderFg, titleBg, 0)
		}
	}

	// Draw bottom border and side borders (skip when maximized)
	if !maximized {
		buf.SetCell(r.X, r.Bottom()-1, bottomLeft, borderFg, borderBg, 0)
		for x := r.X + 1; x < r.Right()-1; x++ {
			buf.SetCell(x, r.Bottom()-1, theme.BorderHorizontal, borderFg, borderBg, 0)
		}
		buf.SetCell(r.Right()-1, r.Bottom()-1, bottomRight, borderFg, borderBg, 0)

		for y := r.Y + 1; y < r.Bottom()-1; y++ {
			buf.SetCell(r.X, y, theme.BorderVertical, borderFg, borderBg, 0)
			buf.SetCell(r.Right()-1, y, theme.BorderVertical, borderFg, borderBg, 0)
		}
	}

	// Place title text and buttons on the center row of the title bar
	titleRow := r.Y + tbh/2

	closeW := textwidth.String(theme.CloseButton)
	minW := textwidth.String(theme.MinButton)
	maxW := textwidth.String(theme.MaxButton)
	snapLW := textwidth.String(theme.SnapLeftButton)
	snapRW := textwidth.String(theme.SnapRightButton)
	buttonsW := closeW + minW
	if w.Resizable {
		buttonsW += maxW + snapLW + snapRW
	}
	borderInset := 1
	if maximized {
		borderInset = 0
	}
	titleSpace := r.Width - 2*borderInset - buttonsW
	if titleSpace < 0 {
		return // on its way from or to the dock
	}
	// The title follows an icon in its own color, and a yellow bell if the
	// window is not focused and has rung it.
	iconPrefix, iconFg := "", titleFg
	if w.Icon != "" {
		iconPrefix = w.Icon + "  "
		if w.IconColor != "" {
			iconFg = hexToColor(w.IconColor)
			if theme.IsLight() {
				iconFg = darkenColor(iconFg, 0.65)
			}
		}
	}
	bellPrefix := ""
	if w.HasBell && !w.Focused {
		bellPrefix = "\U000F0027 " // 󰀧 bell icon
	}
	text := truncateText(iconPrefix+bellPrefix+w.Title, titleSpace)
	titleX := buf.SetText(r.X+borderInset, titleRow, " ", titleFg, titleBg, 0)
	if rest, ok := strings.CutPrefix(text, iconPrefix); ok {
		titleX = buf.SetText(titleX, titleRow, iconPrefix, iconFg, titleBg, AttrBold)
		text = rest
	}
	if rest, ok := strings.CutPrefix(text, bellPrefix); ok {
		titleX = buf.SetText(titleX, titleRow, bellPrefix, levelYellow, titleBg, AttrBold)
		text = rest
	}
	buf.SetText(titleX, titleRow, text+" ", titleFg, titleBg, AttrBold)

	// Compute button hover colors — if accent blends into title bar, invert title colors instead
	btnHoverFg, btnHoverBg := c.AccentFg, c.AccentColor
	if colorsEqual(btnHoverBg, titleBg) {
		btnHoverFg, btnHoverBg = titleBg, titleFg
	}

	// Draw title bar buttons (right side) — highlight on hover
	closeX := r.Right() - borderInset - closeW
	minX := closeX - minW
	if w.Resizable {
		maxStr := theme.MaxButton
		if w.IsMaximized() {
			maxStr = theme.RestoreButton
		}
		maxX := minX - maxW
		snapRX := maxX - snapRW
		snapLX := snapRX - snapLW
		snapLFg, snapLBg := titleFg, titleBg
		if hoverZone == window.HitSnapLeftButton {
			snapLFg, snapLBg = btnHoverFg, btnHoverBg
		}
		snapRFg, snapRBg := titleFg, titleBg
		if hoverZone == window.HitSnapRightButton {
			snapRFg, snapRBg = btnHoverFg, btnHoverBg
		}
		maxFg, maxBg := titleFg, titleBg
		if w.Focused && c.MaxButtonFg != nil {
			maxFg = c.MaxButtonFg
		}
		if hoverZone == window.HitMaxButton {
			maxFg, maxBg = btnHoverFg, btnHoverBg
		}
		buf.SetText(snapLX, titleRow, theme.SnapLeftButton, snapLFg, snapLBg, 0)
		buf.SetText(snapRX, titleRow, theme.SnapRightButton, snapRFg, snapRBg, 0)
		buf.SetText(maxX, titleRow, maxStr, maxFg, maxBg, 0)
	}
	minFg, minBg := titleFg, titleBg
	if w.Focused && c.MinButtonFg != nil {
		minFg = c.MinButtonFg
	}
	if hoverZone == window.HitMinButton {
		minFg, minBg = btnHoverFg, btnHoverBg
	}
	closeFg, closeBg := titleFg, titleBg
	if w.Focused && c.CloseButtonFg != nil {
		closeFg = c.CloseButtonFg
	}
	if hoverZone == window.HitCloseButton {
		closeFg, closeBg = c.ButtonFg, c.ButtonNoBg
	}
	buf.SetText(minX, titleRow, theme.MinButton, minFg, minBg, 0)
	buf.SetText(closeX, titleRow, theme.CloseButton, closeFg, closeBg, 0)
}

// renderWindowTerminalContent draws terminal content, cursor, and unfocused fade.
func renderWindowTerminalContent(buf *Buffer, w *window.Window, theme config.Theme, term *terminal.Terminal, showCursor bool, scrollOffset int) {
	renderWindowTerminalContentWithSnapshot(buf, w, theme, term, showCursor, scrollOffset, nil)
}

func renderWindowTerminalContentWithSnapshot(buf *Buffer, w *window.Window, theme config.Theme, term *terminal.Terminal, showCursor bool, scrollOffset int, copySnap *CopySnapshot) {
	if !w.Visible || w.Minimized || term == nil {
		return
	}
	c := theme.C()
	contentRect := w.ContentRect()
	borderBg := c.InactiveBorderBg
	if w.Focused {
		borderBg = c.ActiveBorderBg
	} else if w.HasNotification {
		borderBg = c.NotificationBg
	}

	// Content colors (default fg/bg + ANSI palette) may come from a per-window
	// theme override. Border/title bar/scroll indicator/cursor accent stay on
	// the global theme so the frame matches the rest of the desktop.
	contentTheme := contentThemeFor(w, theme)
	cc := contentTheme.C()
	contentBg := cc.ContentBg
	if contentBg == nil {
		contentBg = borderBg
	}
	defaultFg := cc.DefaultFg
	palette := paletteOverrideFor(w, theme)
	renderTerminalContentWithSnapshotPalette(buf, contentRect, term, defaultFg, contentBg, scrollOffset, copySnap, palette)

	// Show scroll indicator when scrolled back
	if scrollOffset > 0 {
		maxScroll := term.ScrollbackLen()
		if copySnap != nil {
			maxScroll = copySnap.ScrollbackLen()
		}
		indicator := fmt.Sprintf(" [↑ %d/%d] ", scrollOffset, maxScroll)
		// A maximized window has no border, it covers the last row of the content.
		indicator = textwidth.Truncate(indicator, contentRect.Width, "")
		startX := w.Rect.X + (w.Rect.Width-textwidth.String(indicator))/2
		buf.SetText(startX, w.Rect.Bottom()-1, indicator, c.ActiveBorderFg, c.ActiveBorderBg, 0)
	}

	// Buffer-based cursor: make cursor position visually distinct as a fallback.
	// The real cursor is positioned natively via tea.Cursor on the View (handles
	// shape, blink, and terminal-native rendering). This fallback ensures the
	// cursor cell is always visible even when apps like powerlevel10k set
	// specific colors that might make a simple fg/bg swap invisible.
	if w.Focused && !term.IsCursorHidden() && scrollOffset == 0 {
		// Use accent color for guaranteed cursor visibility.
		// A simple fg/bg swap can produce invisible cursors when
		// terminal apps (p10k, starship) use colors close to the
		// terminal background or when cells have nil/default colors.
		cx, cy := term.CursorPosition()
		highlightCursor(buf, contentRect, cx, cy, theme)
	}

	// Fade unfocused windows toward the desktop background. Both fg and bg
	// recede so the window clearly drops back on monitors with weak contrast,
	// while keeping enough fg/bg separation to stay legible.
	if !w.Focused && theme.UnfocusedFade > 0 {
		dimBg := c.DesktopBg
		for y := contentRect.Y; y < contentRect.Bottom(); y++ {
			for x := contentRect.X; x < contentRect.Right(); x++ {
				if x >= 0 && x < buf.Width && y >= 0 && y < buf.Height {
					cell := &buf.Cells[y][x]
					dFg := desaturateColor(cell.Fg, theme.UnfocusedFade)
					cell.Fg = blendColor(dFg, dimBg, theme.UnfocusedFade*0.40)
					dBg := desaturateColor(cell.Bg, theme.UnfocusedFade)
					dBg = darkenColor(dBg, 1.0-theme.UnfocusedFade*0.30)
					cell.Bg = blendColor(dBg, dimBg, theme.UnfocusedFade*0.60)
				}
			}
		}
	}
}

// renderTerminalContent copies the VT emulator screen into the buffer using per-cell access.
// defaultFg/defaultBg are used when the VT cell has nil colors (terminal default).
// scrollOffset > 0 means we're viewing scrollback: top portion shows scrollback lines,
// bottom portion shows the emulator's visible screen (minus scrollOffset rows from top).
func renderTerminalContent(buf *Buffer, area geometry.Rect, term *terminal.Terminal, defaultFg, defaultBg color.Color, scrollOffset int) {
	renderTerminalContentWithSnapshot(buf, area, term, defaultFg, defaultBg, scrollOffset, nil)
}

// renderTerminalContentWithSnapshotPalette renders terminal content and, when
// palette is non-nil, remaps any palette-indexed (BasicColor/IndexedColor 0–15)
// Fg/Bg values in the painted region to the palette's RGB. This is how a
// per-window theme override escapes the host terminal applying its own 16
// colors: by the time BufferToString runs, palette-indexed cells have become
// truecolor and are emitted as \e[38;2;R;G;Bm.
func renderTerminalContentWithSnapshotPalette(buf *Buffer, area geometry.Rect, term *terminal.Terminal, defaultFg, defaultBg color.Color, scrollOffset int, copySnap *CopySnapshot, palette *[16]color.Color) {
	renderTerminalContentWithSnapshot(buf, area, term, defaultFg, defaultBg, scrollOffset, copySnap)
	if palette == nil {
		return
	}
	yEnd := area.Y + area.Height
	xEnd := area.X + area.Width
	for y := area.Y; y < yEnd; y++ {
		if y < 0 || y >= buf.Height {
			continue
		}
		row := buf.Cells[y]
		for x := area.X; x < xEnd; x++ {
			if x < 0 || x >= buf.Width {
				continue
			}
			cell := &row[x]
			cell.Fg = remapPaletteColor(cell.Fg, palette)
			cell.Bg = remapPaletteColor(cell.Bg, palette)
		}
	}
}

func renderTerminalContentWithSnapshot(buf *Buffer, area geometry.Rect, term *terminal.Terminal, defaultFg, defaultBg color.Color, scrollOffset int, copySnap *CopySnapshot) {
	if term == nil {
		return
	}
	var screen [][]terminal.ScreenCell
	historyLine := term.ScrollbackLine
	if copySnap != nil {
		screen, historyLine = copySnap.Screen, copySnap.ScrollbackLine
	} else {
		screen, _, _ = term.SnapshotScreen()
	}
	for dy := range area.Height {
		var cells []terminal.ScreenCell
		if dy < scrollOffset {
			cells = historyLine(scrollOffset - 1 - dy) // line 0 is the one just above the screen
		} else if at := dy - max(scrollOffset, 0); at < len(screen) {
			cells = screen[at]
		}
		drawTerminalRow(buf, area.X, area.Y+dy, area.Width, cells, defaultFg, defaultBg)
	}
}

// drawTerminalRow draws a row of a terminal, filled up with blanks to width.
func drawTerminalRow(buf *Buffer, x, y, width int, cells []terminal.ScreenCell, defaultFg, defaultBg color.Color) {
	for dx := 0; dx < width; {
		cell := Cell{Char: ' ', Fg: defaultFg, Bg: defaultBg, Width: 1}
		if dx < len(cells) && cells[dx].Width != 0 {
			src := &cells[dx]
			if src.Fg != nil {
				cell.Fg = src.Fg
			}
			if src.Bg != nil {
				cell.Bg = src.Bg
			}
			cell.Attrs = src.Attrs
			// A wide character that does not fit would cover the border.
			if w := max(int(src.Width), 1); dx+w <= width {
				cell.Width = int8(w)
				cell.Char = firstRune(src.Content)
				if len(src.Content) > utf8.RuneLen(cell.Char) {
					cell.Content = stripVS16(src.Content, w)
				}
			}
		}
		buf.put(x+dx, y, cell)
		dx += int(cell.Width)
	}
}

// highlightCursor marks the character at a position of an area.
func highlightCursor(buf *Buffer, area geometry.Rect, x, y int, theme config.Theme) {
	x, y = x+area.X, y+area.Y
	if x < max(area.X, 0) || x >= min(area.Right(), buf.Width) || y < max(area.Y, 0) || y >= min(area.Bottom(), buf.Height) {
		return
	}
	if x > area.X && x > 0 && buf.Cells[y][x].Width == 0 {
		x-- // on the second half of a wide character
	}
	c := theme.C()
	buf.Cells[y][x].Fg, buf.Cells[y][x].Bg = c.AccentFg, c.AccentColor
}

// renderSearchHighlights highlights all search matches in the visible viewport.
func renderSearchHighlights(buf *Buffer, area geometry.Rect, snap *CopySnapshot, scrollOffset int, query string, theme config.Theme) {
	query = copySearchText(query)
	if query == "" {
		return
	}
	c := theme.C()
	for dy := 0; dy < area.Height; dy++ {
		cells := snap.Line(snap.ScrollbackLen() - scrollOffset + dy)
		text := copySearchText(cellsToString(cells))
		for from := 0; ; {
			at := strings.Index(text[from:], query)
			if at < 0 {
				break
			}
			from += at
			first := utf8.RuneCountInString(text[:from])
			for i := range utf8.RuneCountInString(query) {
				x, y := area.X+textColumn(cells, first+i), area.Y+dy
				if x < min(area.Right(), buf.Width) && y < buf.Height {
					buf.Cells[y][x].Fg = c.ContentBg
					buf.Cells[y][x].Bg = c.AccentColor
				}
			}
			_, size := utf8.DecodeRuneInString(text[from:])
			from += size
		}
	}
}

// renderSelection highlights selected cells by inverting fg/bg.
func renderSelection(buf *Buffer, contentRect geometry.Rect, start, end geometry.Point, scrollOffset, scrollbackLen, contentH int) {
	// Normalize: ensure start <= end
	sLine, sCol := start.Y, start.X
	eLine, eCol := end.Y, end.X
	if sLine > eLine || (sLine == eLine && sCol > eCol) {
		sLine, eLine = eLine, sLine
		sCol, eCol = eCol, sCol
	}

	for dy := 0; dy < contentH; dy++ {
		absLine := mouseToAbsLine(dy, scrollOffset, scrollbackLen, contentH)
		if absLine < sLine || absLine > eLine {
			continue
		}
		colStart := 0
		colEnd := contentRect.Width
		if absLine == sLine {
			colStart = sCol
		}
		if absLine == eLine {
			colEnd = eCol + 1
		}
		if colStart < 0 {
			colStart = 0
		}
		if colEnd > contentRect.Width {
			colEnd = contentRect.Width
		}
		for dx := colStart; dx < colEnd; dx++ {
			bx := contentRect.X + dx
			by := contentRect.Y + dy
			if bx >= 0 && bx < buf.Width && by >= 0 && by < buf.Height {
				cell := &buf.Cells[by][bx]
				cell.Fg, cell.Bg = cell.Bg, cell.Fg
			}
		}
	}
}

// renderScrollbar draws a scrollbar on the right border of the window in copy mode.
func renderScrollbar(buf *Buffer, w *window.Window, theme config.Theme, term *terminal.Terminal, scrollOffset int) {
	renderScrollbarWithSnapshot(buf, w, theme, term, scrollOffset, nil)
}

func renderScrollbarWithSnapshot(buf *Buffer, w *window.Window, theme config.Theme, term *terminal.Terminal, scrollOffset int, copySnap *CopySnapshot) {
	r := w.Rect
	trackX := r.Right() - 1
	trackTop := r.Y + 1
	trackBot := r.Bottom() - 2 // above bottom border
	renderScrollbarCore(buf, trackX, trackTop, trackBot, w.ContentRect().Height, theme, term, scrollOffset, copySnap)
}

// renderPaneScrollbar draws a scrollbar on the right edge of a pane's content rect.
// Used for copy mode in split panes where there is no window-level right border.
func renderPaneScrollbar(buf *Buffer, contentRect geometry.Rect, theme config.Theme, term *terminal.Terminal, scrollOffset int, copySnap *CopySnapshot) {
	trackX := contentRect.Right() - 1
	trackTop := contentRect.Y
	trackBot := contentRect.Bottom() - 1
	renderScrollbarCore(buf, trackX, trackTop, trackBot, contentRect.Height, theme, term, scrollOffset, copySnap)
}

// renderScrollbarCore draws a scrollbar track with thumb at the given position.
func renderScrollbarCore(buf *Buffer, trackX, trackTop, trackBot, contentH int, theme config.Theme, term *terminal.Terminal, scrollOffset int, copySnap *CopySnapshot) {
	trackH := trackBot - trackTop + 1
	if trackH < 3 {
		return
	}

	sbLen := term.ScrollbackLen()
	termH := term.Height()
	if copySnap != nil {
		sbLen = copySnap.ScrollbackLen()
		termH = copySnap.Height
	}
	totalLines := sbLen + termH
	if totalLines <= contentH {
		return // no scrollbar needed
	}

	thumbH := trackH * contentH / totalLines
	if thumbH < 1 {
		thumbH = 1
	}
	// scrollOffset=0 means viewing bottom (most recent), scrollOffset=sbLen means top
	viewTop := totalLines - contentH - scrollOffset
	thumbPos := trackH * viewTop / totalLines
	if thumbPos+thumbH > trackH {
		thumbPos = trackH - thumbH
	}
	if thumbPos < 0 {
		thumbPos = 0
	}

	c := theme.C()
	trackFg := c.InactiveBorderFg
	trackBg := c.InactiveBorderBg
	thumbFg := c.ActiveBorderFg

	for dy := 0; dy < trackH; dy++ {
		y := trackTop + dy
		if y < 0 || y >= buf.Height || trackX < 0 || trackX >= buf.Width {
			continue
		}
		if dy >= thumbPos && dy < thumbPos+thumbH {
			buf.SetCell(trackX, y, '▓', thumbFg, trackBg, 0)
		} else {
			buf.SetCell(trackX, y, '░', trackFg, trackBg, 0)
		}
	}
}

// renderCopySearchBar draws the copy-mode search prompt inside the focused window.
func renderCopySearchBar(buf *Buffer, w *window.Window, theme config.Theme, query string, dir int, matchIdx, matchCount int) {
	if w == nil || !w.Visible || w.Minimized {
		return
	}
	renderCopySearchBarInRect(buf, w.ContentRect(), theme, query, dir, matchIdx, matchCount)
}

// renderCopySearchBarInRect draws the copy-mode search prompt inside a content rect.
// Works for both regular windows and split panes.
func renderCopySearchBarInRect(buf *Buffer, cr geometry.Rect, theme config.Theme, query string, dir int, matchIdx, matchCount int) {
	if cr.Width <= 0 || cr.Height <= 0 {
		return
	}

	prefix := "/"
	if dir < 0 {
		prefix = "?"
	}
	// Build match count suffix
	countStr := ""
	if query != "" {
		if matchCount > 0 {
			countStr = fmt.Sprintf(" [%d/%d]", matchIdx+1, matchCount)
		} else {
			countStr = " [0/0]"
		}
	}
	text := " " + prefix + query + "\u2588" + countStr + " "
	text = textwidth.TruncateLeft(text, cr.Width, "")
	textW := textwidth.String(text)
	barW := textW + 2
	if barW < 20 {
		barW = 20
	}
	if barW > cr.Width {
		barW = cr.Width
	}
	barX := cr.X + (cr.Width-barW)/2
	barY := cr.Y

	c := theme.C()
	for dx := 0; dx < barW; dx++ {
		bx := barX + dx
		if bx >= 0 && bx < buf.Width && barY >= 0 && barY < buf.Height {
			buf.Cells[barY][bx] = Cell{Char: ' ', Fg: c.AccentFg, Bg: c.AccentColor, Width: 1}
		}
	}

	buf.SetText(barX+(barW-textW)/2, barY, text, c.AccentFg, c.AccentColor, 0)
}

// renderCopyCursor draws the copy mode cursor as a highlighted cell in the viewport.
func renderCopyCursor(buf *Buffer, contentRect geometry.Rect, cursorX, cursorY, scrollOffset, scrollbackLen, contentH int, theme config.Theme) {
	row := absLineToContentRow(cursorY, scrollOffset, scrollbackLen, contentH)
	if row < 0 || row >= contentH {
		return
	}
	highlightCursor(buf, contentRect, cursorX, row, theme)
}

// renderWindowHints draws contextual keyboard shortcut hints in the bottom
// border of the focused window, adapting to the current input mode.
func renderWindowHints(buf *Buffer, w *window.Window, theme config.Theme, mode InputMode, kb config.KeyBindings, selActive bool, searchQuery string) {
	if w == nil || !w.Visible || w.Minimized {
		return
	}
	r := w.Rect
	if r.Width < 20 {
		return
	}
	if w.IsMaximized() {
		return // no bottom border when maximized
	}

	var hints string
	switch mode {
	case ModeCopy:
		if searchQuery != "" {
			hints = " n/N:next/prev  v:select  y:yank  q:quit "
		} else if selActive {
			hints = " y:yank  o:swap  w/b:word  $:eol  q:quit "
		} else {
			hints = " /:search  v:select  Y:line  hjkl  q:quit "
		}
	case ModeTerminal:
		pfx := strings.ToUpper(kb.Prefix)
		if w.IsSplit() {
			hints = " " + pfx + ":prefix  o:pane  %:split  x:close  arrows:focus "
		} else {
			hints = " " + pfx + ":prefix  " + pfx + " " + kb.Help + ":help  " + kb.QuickNextWindow + "/" + kb.QuickPrevWindow + ":switch "
		}
	default: // ModeNormal
		hints = " " + kb.EnterTerminal + ":terminal  " + kb.NewTerminal + ":new  " + kb.CloseWindow + ":close  " + kb.Launcher + ":launcher  " + kb.NextWindow + ":next  " + kb.Help + ":help "
	}

	c := theme.C()
	borderBg := c.InactiveBorderBg
	if w.Focused {
		borderBg = c.ActiveBorderBg
	}
	// Leave 1 cell margin on each side
	buf.SetText(r.X+1, r.Bottom()-1, textwidth.Truncate(hints, r.Width-2, ""), c.SubtleFg, borderBg, 0)
}

// renderExitedOverlay draws a centered "Press r to restart, q to close" message
// over the content area of an exited window.
func renderExitedOverlay(buf *Buffer, w *window.Window, theme config.Theme) {
	cr := w.ContentRect()
	if cr.Width < 10 || cr.Height < 3 {
		return
	}

	msg := " Press r to restart, q to close "
	if len(msg) > cr.Width-2 {
		msg = textwidth.Truncate(" r=restart q=close ", cr.Width, "")
	}

	// Center the overlay message in the content area
	overlayX := cr.X + (cr.Width-len(msg))/2
	overlayY := cr.Y + cr.Height/2

	// Draw message with high-contrast styling
	overlayBg := color.RGBA{R: 180, G: 30, B: 30, A: 255}
	overlayFg := color.RGBA{R: 220, G: 220, B: 220, A: 255}
	buf.SetText(overlayX, overlayY, msg, overlayFg, overlayBg, 0)
}

// closedWindow is what is left of a window that has been closed: a picture of it.
type closedWindow struct {
	window  window.Window
	content *Buffer
}

// pictureOf returns a picture of a window as it is now.
func (m *Model) pictureOf(w *window.Window) *closedWindow {
	c := &closedWindow{window: *w}
	c.window.Rect = geometry.Rect{Width: w.Rect.Width, Height: w.Rect.Height}
	whole := NewBuffer(w.Rect.Width, w.Rect.Height, "")
	if w.IsSplit() {
		renderSplitWindow(whole, &c.window, m.theme, m.terminals, false, 0, SelectionInfo{}, window.HitNone)
	} else {
		renderWindowChrome(whole, &c.window, m.theme, window.HitNone)
		renderWindowTerminalContent(whole, &c.window, m.theme, m.terminals[w.ID], false, 0)
	}
	area := c.window.ContentRect()
	c.content = &Buffer{Width: area.Width, Height: area.Height}
	for _, row := range whole.Cells[area.Y:area.Bottom()] {
		c.content.Cells = append(c.content.Cells, row[area.X:area.Right()])
	}
	return c
}

// draw draws the window in another size, with as much of its content as there is room for.
func (c *closedWindow) draw(buf *Buffer, rect geometry.Rect, theme config.Theme) {
	w, content := c.window, *c.content
	w.Rect = rect
	renderWindowChrome(buf, &w, theme, window.HitNone)
	area := w.ContentRect()
	content.Width, content.Height = min(content.Width, area.Width), min(content.Height, area.Height)
	buf.Blit(area.X, area.Y, &content)
}
