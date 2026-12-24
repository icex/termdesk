package app

import (
	"fmt"

	"github.com/icex/termdesk/internal/config"
	"github.com/icex/termdesk/internal/terminal"
	"github.com/icex/termdesk/internal/textwidth"
	"github.com/icex/termdesk/pkg/geometry"
)

// renderQuakeTerminal draws the quake dropdown terminal directly into the buffer.
// The quake terminal has no side borders, no top border, no titlebar — only a
// bottom border line. It renders from (0,0) to (width, animH).
// scrollOffset shifts the content for copy mode scrollback.
func renderQuakeTerminal(buf *Buffer, term *terminal.Terminal, theme config.Theme, animH int, width int, scrollOffset int, copySnap *CopySnapshot) {
	if term == nil || animH <= 0 || width <= 0 {
		return
	}

	c := theme.C()
	contentBg := c.ContentBg
	contentFg := c.ActiveTitleFg
	borderFg := c.AccentColor

	// Content area: rows 0 through animH-2 (animH-1 is the bottom border)
	contentH := animH - 1
	if contentH < 0 {
		contentH = 0
	}

	if contentH > 0 {
		area := geometry.Rect{X: 0, Y: 0, Width: width, Height: contentH}
		renderTerminalContentWithSnapshot(buf, area, term, contentFg, contentBg, scrollOffset, copySnap)
	}

	// Bottom border — simple horizontal line
	borderY := animH - 1
	if borderY >= 0 && borderY < buf.Height {
		for x := 0; x < width && x < buf.Width; x++ {
			buf.SetCell(x, borderY, '─', borderFg, contentBg, 0)
		}
	}

	// Scroll indicator in border when scrolled back
	if scrollOffset > 0 && borderY >= 0 && borderY < buf.Height {
		maxScroll := term.ScrollbackLen()
		if copySnap != nil {
			maxScroll = copySnap.ScrollbackLen()
		}
		indicator := fmt.Sprintf(" [↑ %d/%d] ", scrollOffset, maxScroll)
		startX := (width - textwidth.String(indicator)) / 2
		buf.SetText(startX, borderY, indicator, c.ActiveBorderFg, c.ActiveBorderBg, 0)
	}
}
