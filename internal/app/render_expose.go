package app

import (
	"fmt"

	"github.com/icex/termdesk/internal/config"
	"github.com/icex/termdesk/internal/textwidth"
	"github.com/icex/termdesk/internal/window"
	"github.com/icex/termdesk/pkg/geometry"
)

// renderExposeSearchBar draws the search/filter bar near the top of the exposé view.
func renderExposeSearchBar(buf *Buffer, theme config.Theme, filter string, wa geometry.Rect) {
	c := theme.C()
	text := " \u2315 " + filter + "\u2588 " // ⌕ filter█
	textW := textwidth.String(text)
	barW := textW + 2 // 1 padding each side
	if barW < 20 {
		barW = 20
	}
	barX := wa.X + (wa.Width-barW)/2
	barY := wa.Y + 1

	// Draw bar background
	for dx := 0; dx < barW; dx++ {
		bx := barX + dx
		if bx >= 0 && bx < buf.Width && barY >= 0 && barY < buf.Height {
			buf.Cells[barY][bx] = Cell{Char: ' ', Fg: c.AccentFg, Bg: c.AccentColor, Width: 1}
		}
	}
	// Draw text centered within bar
	buf.SetText(barX+(barW-textW)/2, barY, text, c.AccentFg, c.AccentColor, 0)
}

// renderExposeMiniWindow draws a single mini window preview at the given position.
// If focused, the title is rendered using the big half-block font. Otherwise bold plain text.
func renderExposeMiniWindow(buf *Buffer, theme config.Theme, w *window.Window, x, y, mw, mh int, focused bool, winNum int) {
	borderFg := theme.InactiveBorderFg
	borderBg := theme.InactiveBorderBg
	titleFg := theme.InactiveTitleFg
	if focused {
		borderFg = theme.ActiveBorderFg
		borderBg = theme.ActiveBorderBg
		titleFg = theme.ActiveTitleFg
	}

	// Draw mini border — top
	buf.Set(x, y, theme.BorderTopLeft, borderFg, borderBg)
	for dx := 1; dx < mw-1; dx++ {
		buf.Set(x+dx, y, theme.BorderHorizontal, borderFg, borderBg)
	}
	buf.Set(x+mw-1, y, theme.BorderTopRight, borderFg, borderBg)

	// Fill content area with content bg
	contentBg := theme.ContentBg
	if contentBg == "" {
		contentBg = borderBg
	}
	for dy := 1; dy < mh-1; dy++ {
		buf.Set(x, y+dy, theme.BorderVertical, borderFg, borderBg)
		for dx := 1; dx < mw-1; dx++ {
			buf.Set(x+dx, y+dy, ' ', borderFg, contentBg)
		}
		buf.Set(x+mw-1, y+dy, theme.BorderVertical, borderFg, borderBg)
	}

	// Bottom border
	if mh > 1 {
		buf.Set(x, y+mh-1, theme.BorderBottomLeft, borderFg, borderBg)
		for dx := 1; dx < mw-1; dx++ {
			buf.Set(x+dx, y+mh-1, theme.BorderHorizontal, borderFg, borderBg)
		}
		buf.Set(x+mw-1, y+mh-1, theme.BorderBottomRight, borderFg, borderBg)
	}

	if mh <= 2 {
		return
	}

	innerW := mw - 2
	innerH := mh - 2
	fgColor := hexToColor(titleFg)
	bgColor := hexToColor(contentBg)

	// Focused window: only the title. Thumbnails: "N: Title".
	label, attrs := w.Title, uint8(AttrBold)
	if !focused {
		label, attrs = fmt.Sprintf("%d: %s", winNum, w.Title), 0
	}
	label = truncateText(label, innerW)
	buf.SetText(x+1+(innerW-textwidth.String(label))/2, y+1+innerH/2, label, fgColor, bgColor, attrs)
}

// RenderExpose renders the exposé overview with the focused window centered and larger.
// Unfocused windows are shown as small thumbnails in the background.
// filter is the current search string (empty = show all).
// minimizeToDock tells whether minimized windows have a number, too.
func RenderExpose(wm *window.Manager, theme config.Theme, filter string, minimizeToDock bool) *Buffer {
	wa := wm.WorkArea()
	fullWidth := wa.Width
	fullHeight := wa.Height + wa.Y + wm.ReservedBottom()
	if fullWidth <= 0 || fullHeight <= 0 {
		return AcquireThemedBuffer(1, 1, theme)
	}

	buf := AcquireThemedBuffer(fullWidth, fullHeight, theme)

	visible, winNumMap := exposeWindows(wm, filter, minimizeToDock)
	if len(visible) == 0 {
		msg := "No open windows"
		x := (fullWidth - len(msg)) / 2
		y := fullHeight / 2
		buf.SetText(x, y, msg, hexToColor(theme.ActiveTitleFg), hexToColor(theme.DesktopBg), 0)
		return buf
	}

	// If focused is not in filtered set, use first
	focusedWin := visible[0]
	for _, w := range visible {
		if w.Focused {
			focusedWin = w
		}
	}

	// -- Draw unfocused windows as small thumbnails along the bottom strip --
	thumbs := exposeBgTargets(visible, focusedWin.ID, wa)
	for _, w := range visible {
		if r, ok := thumbs[w.ID]; ok {
			renderExposeMiniWindow(buf, theme, w, r.X, r.Y, r.Width, r.Height, false, winNumMap[w.ID])
		}
	}

	// -- Draw focused window centered at 50% of its actual size --
	r := exposeTargetRect(focusedWin, wa, true)
	renderExposeMiniWindow(buf, theme, focusedWin, r.X, r.Y, r.Width, r.Height, true, winNumMap[focusedWin.ID])

	// -- Draw search bar when filter is active --
	if filter != "" {
		renderExposeSearchBar(buf, theme, filter, wa)
	}

	return buf
}

// RenderExposeTransition draws windows at their animated positions during expose enter/exit.
func RenderExposeTransition(wm *window.Manager, theme config.Theme, animations []Animation, filter string, minimizeToDock bool) *Buffer {
	wa := wm.WorkArea()
	fullWidth := wa.Width
	fullHeight := wa.Height + wa.Y + wm.ReservedBottom()
	if fullWidth <= 0 || fullHeight <= 0 {
		return AcquireThemedBuffer(1, 1, theme)
	}

	buf := AcquireThemedBuffer(fullWidth, fullHeight, theme)

	// Build animation lookup
	animMap := make(map[string]*Animation)
	for i := range animations {
		a := &animations[i]
		if (a.Type == AnimExpose || a.Type == AnimExposeExit) && !a.Done {
			animMap[a.WindowID] = a
		}
	}

	transVisible, winNumMap := exposeWindows(wm, filter, minimizeToDock)

	// Compute expose target rects as fallback for windows without animations.
	// Without this, non-animated windows render at w.Rect (desktop position).
	var focusedWin *window.Window
	for _, w := range transVisible {
		if w.Focused {
			focusedWin = w
			break
		}
	}
	if focusedWin == nil && len(transVisible) > 0 {
		focusedWin = transVisible[0]
	}
	exposeFallback := make(map[string]geometry.Rect)
	if focusedWin != nil {
		exposeFallback[focusedWin.ID] = exposeTargetRect(focusedWin, wa, true)
		bgTargets := exposeBgTargets(transVisible, focusedWin.ID, wa)
		for id, r := range bgTargets {
			exposeFallback[id] = r
		}
	}

	// Draw unfocused windows first (behind), then focused on top
	for _, w := range wm.Windows() {
		if winNumMap[w.ID] == 0 || w.Focused {
			continue
		}
		renderExposeTransitionWindow(buf, theme, w, animMap, exposeFallback, winNumMap[w.ID])
	}
	for _, w := range wm.Windows() {
		if winNumMap[w.ID] == 0 || !w.Focused {
			continue
		}
		renderExposeTransitionWindow(buf, theme, w, animMap, exposeFallback, winNumMap[w.ID])
	}

	// Draw search bar when filter is active
	if filter != "" {
		renderExposeSearchBar(buf, theme, filter, wa)
	}

	return buf
}

func renderExposeTransitionWindow(buf *Buffer, theme config.Theme, w *window.Window, animMap map[string]*Animation, exposeFallback map[string]geometry.Rect, winNum int) {
	r := w.Rect
	if a, ok := animMap[w.ID]; ok {
		r = a.currentRect()
	} else if fb, ok := exposeFallback[w.ID]; ok {
		r = fb
	}
	if r.Width < 3 || r.Height < 3 {
		return
	}
	renderExposeMiniWindow(buf, theme, w, r.X, r.Y, r.Width, r.Height, w.Focused, winNum)
}
