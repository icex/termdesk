package app

import (
	"time"

	"github.com/icex/termdesk/internal/window"
)

// Some SSH clients do not report focus loss or pointer departure. Bound how
// long an unattended tooltip can obscure the terminal in those clients.
const tooltipLifetime = 5 * time.Second

type tooltipExpiredMsg uint64

func (m *Model) dismissTooltip() {
	m.tooltipText = ""
	m.tooltipGeneration++
	m.hoverButtonZone = window.HitNone
	m.hoverButtonWindowID = ""
	m.hoverMenuLabel = -1
	m.hoverWidgetName = ""
	// HoverIndex also represents keyboard selection. Keep that selection so
	// the next navigation key still advances from the current dock item.
	if !m.dockFocused {
		m.dock.SetHover(-1)
	}
}
