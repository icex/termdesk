package handover

import (
	"github.com/icex/termdesk/internal/clipboard"
	"github.com/icex/termdesk/internal/window"
)

// App is the desktop with all its programs.
type App struct {
	Width, Height int // of the screen

	Active     Workspace
	Background []Workspace

	Quake       *Terminal // nil if it has not been opened
	QuakeOpen   bool
	QuakeHeight int // in percent of the screen

	TerminalMode      bool // keys go to the focused program
	TerminalModeAfter bool // the same once the quake terminal is closed
	SyncPanes         bool

	Tiling       bool
	TilingLayout string
	TilePreset   string         // where the next window goes
	TileSlots    map[string]int // of minimized windows

	Dock      []string          // the windows in its order, for builds that do not know Window.Order
	Clipboard []clipboard.Entry // the newest first
}

// Fds returns the descriptors of all terminals.
func (a App) Fds() []int {
	var fds []int
	for _, ws := range append([]Workspace{a.Active}, a.Background...) {
		for _, term := range ws.Terminals {
			fds = append(fds, term.Fd)
		}
	}
	if a.Quake != nil {
		fds = append(fds, a.Quake.Fd)
	}
	return fds
}

// Workspace is a set of windows with their programs.
type Workspace struct {
	Path        string
	SaveBlocked bool
	Windows     []Window            // the front one last
	Terminals   map[string]Terminal // by the ID of the window or pane
}

// Window is a window without its content.
type Window struct {
	window.Window
	Splits string // SplitRoot, as window.EncodeSplitTree writes it
}
