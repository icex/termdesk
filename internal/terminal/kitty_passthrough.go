package terminal

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
	"github.com/icex/termdesk/internal/logging"
	"github.com/icex/termdesk/internal/ttyprobe"
	"github.com/icex/termdesk/pkg/geometry"
)

// kittyPassDbg is a temporary debug logger for Kitty graphics passthrough.
func kittyPassDbg(format string, args ...any) { logging.Debug(format, args...) }

// KittyPassthrough manages forwarding Kitty graphics protocol sequences from
// child PTY applications to the real host terminal. It remaps image IDs to
// prevent collisions between windows, tracks placements for visibility updates,
// and accumulates output for batch flushing.
type KittyPassthrough struct {
	mu            sync.Mutex
	enabled       bool
	placements    map[string]map[uint32]*KittyPlacement // windowID → host placement ID → placement
	images        map[string][]*kittyImage              // windowID → images, oldest first
	nextHostID    uint32                                // for images and placements
	pendingOutput []byte
	pendingDirect map[string]*KittyCommand // windowID → image whose chunks are arriving
	cellPixelW    int
	cellPixelH    int
}

// kittyImage is an image a program sent to the host terminal.
type kittyImage struct {
	guestID       uint32 // ID the program gave it, or 0
	number        uint32 // number the program gave it, or 0
	hostID        uint32
	width, height int // in pixels
}

// KittyPlacement tracks a placed image for visibility management.
type KittyPlacement struct {
	GuestImageID    uint32
	HostImageID     uint32
	PlacementID     uint32 // ID the program gave it, or 0
	HostPlacementID uint32
	WindowID        string
	GuestX          int // cursor X in guest terminal at placement time
	AbsoluteLine    int // linesScrolled + cursorY at placement time
	HostX           int // actual screen X
	HostY           int // actual screen Y
	Cols            int // display columns
	Rows            int // original image rows
	DisplayRows     int // capped rows for display
	Hidden          bool
	PixelWidth      int // actual image pixel width (for correct source clipping)
	PixelHeight     int // actual image pixel height (for correct source clipping)

	// Source clipping (preserved for re-placement)
	SourceX      int
	SourceY      int
	SourceWidth  int
	SourceHeight int
	XOffset      int
	YOffset      int
	ZIndex       int32
	Virtual      bool
	IsAltScreen  bool // placed during alt screen

	// Current clipping
	ClipTop         int
	MaxShowable     int
	MaxShowableCols int

	// Deferred placement: don't transition Hidden→visible until the
	// emulator scrollback reaches this value. Cursor injection newlines
	// (in safeEmuWrite) cause scrolling AFTER the callback has recorded
	// the placement, creating a race — refresh sees stale scrollback
	// and places the image at a pre-scroll position (off-screen flash).
	// Set to 0 for immediate show (no cursor injection expected).
	ReadyScrollback int

	// ShownAt is the monotonic time when the placement was last
	// transitioned from hidden→visible. Used by heuristics that must
	// avoid evicting an image immediately after it was painted (zero
	// value means "never shown yet").
	ShownAt time.Time
}

// KittyWindowInfo provides window position/state for placement refresh.
type KittyWindowInfo struct {
	WindowX       int
	WindowY       int
	ContentOffX   int
	ContentOffY   int
	ContentWidth  int // content area width (window width minus borders)
	ContentHeight int // content area height (window height minus titlebar and border)
	Width         int
	Height        int
	Visible       bool
	Above         []geometry.Rect // the images that they cover are hidden
	LinesScrolled int             // Terminal.LinesScrolled
	ScrollOffset  int
	IsManipulated bool // being dragged/resized
	ZOrder        int
	IsAltScreen   bool
}

// PlacementResult returned to caller for cursor space reservation.
type PlacementResult struct {
	Rows       int
	Cols       int
	CursorMove int
}

// NewKittyPassthrough creates a new Kitty graphics passthrough.
// It detects whether the host terminal supports Kitty graphics.
func NewKittyPassthrough(cellPixelW, cellPixelH int) *KittyPassthrough {
	enabled := detectKittyGraphicsSupport()
	kittyPassDbg("NewKittyPassthrough: enabled=%v cellPx=%dx%d TERM_PROGRAM=%s TERM=%s",
		enabled, cellPixelW, cellPixelH, os.Getenv("TERM_PROGRAM"), os.Getenv("TERM"))
	return &KittyPassthrough{
		enabled:       enabled,
		placements:    make(map[string]map[uint32]*KittyPlacement),
		images:        make(map[string][]*kittyImage),
		nextHostID:    1,
		pendingDirect: make(map[string]*KittyCommand),
		cellPixelW:    cellPixelW,
		cellPixelH:    cellPixelH,
	}
}

// detectKittyGraphicsSupport checks if the host terminal supports Kitty graphics.
// First checks TERMDESK_GRAPHICS (propagated through session system), then
// tries env-based detection, then falls back to an active /dev/tty query.
func detectKittyGraphicsSupport() bool {
	// Session system propagation: BuildAppEnv() detected graphics from the
	// host terminal's env before stripping and set this flag.
	if os.Getenv("TERMDESK_GRAPHICS") == "kitty" {
		return true
	}
	// Direct env checks (for non-session or direct --app usage)
	if os.Getenv("KITTY_WINDOW_ID") != "" {
		return true
	}
	if os.Getenv("WEZTERM_PANE") != "" {
		return true
	}
	tp := os.Getenv("TERM_PROGRAM")
	switch tp {
	case "WezTerm", "kitty", "ghostty":
		return true
	}
	// Konsole also supports Kitty graphics
	if os.Getenv("KONSOLE_DBUS_SESSION") != "" || os.Getenv("KONSOLE_VERSION") != "" {
		return true
	}
	// Do NOT call detectKittyByTTYQuery() here — this runs inside the --app
	// child behind a PTY proxy. Opening /dev/tty accesses the slave PTY (not
	// the real terminal), and term.MakeRaw corrupts the PTY state for BubbleTea.
	// Graphics detection is handled by the session launcher:
	//   - createAndAttach() calls DetectKittyGraphicsTTY() on the real terminal
	//   - BuildAppEnv() propagates TERMDESK_GRAPHICS=kitty to the child
	return false
}

// DetectKittyGraphicsTTY sends a Kitty graphics query directly to /dev/tty.
// Exported for use by the session launcher — must be called BEFORE Setsid
// detaches the controlling terminal. Over SSH, env-based detection fails
// (TERM_PROGRAM etc. are not forwarded), but a TTY query reaches the user's
// real terminal through the SSH channel.
func DetectKittyGraphicsTTY() bool {
	return detectKittyByTTYQuery()
}

// detectKittyByTTYQuery sends a Kitty graphics query to /dev/tty and checks
// for an OK response. Uses raw mode with a short timeout.
func detectKittyByTTYQuery() bool {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer tty.Close()

	fd := tty.Fd()
	oldState, err := term.MakeRaw(fd)
	if err != nil {
		return false
	}
	defer term.Restore(fd, oldState)

	// Send Kitty graphics query with a unique image ID
	query := "\x1b_Ga=q,i=31415926,s=1,v=1,t=d,f=24;AAAA\x1b\\"
	resp := ttyprobe.Ask(tty, tty, query, `\x1b_G[^\x1b]*\x1b\\`, 500*time.Millisecond)
	return bytes.Contains(resp, []byte("OK"))
}

// HostTermProgram returns the real host terminal's identity, or "".
// Used to propagate TERM_PROGRAM to child PTY processes so image tools
// (kitten, chafa, …) see the actual host terminal (e.g. "ghostty") instead
// of a spoofed value.
//
// In session mode the session server strips TERM_PROGRAM before spawning
// the --app child (to keep BT v2 from enabling features behind a PTY proxy)
// and preserves the original under TERMDESK_HOST_TERM_PROGRAM. Prefer the
// shadow var; fall back to TERM_PROGRAM for direct (non-session) runs.
func HostTermProgram() string {
	if v := os.Getenv("TERMDESK_HOST_TERM_PROGRAM"); v != "" {
		return v
	}
	return os.Getenv("TERM_PROGRAM")
}

// IsEnabled returns whether Kitty graphics passthrough is active.
func (kp *KittyPassthrough) IsEnabled() bool {
	kp.mu.Lock()
	defer kp.mu.Unlock()
	return kp.enabled
}

// HasPending tells whether there is output for FlushPending.
func (kp *KittyPassthrough) HasPending() bool {
	kp.mu.Lock()
	defer kp.mu.Unlock()
	return len(kp.pendingOutput) > 0
}

// FlushPending returns and clears accumulated APC output bytes. The commands must get to
// the terminal in this order: it can only show images that it has got.
func (kp *KittyPassthrough) FlushPending() []byte {
	kp.mu.Lock()
	defer kp.mu.Unlock()
	if len(kp.pendingOutput) == 0 {
		return nil
	}
	out := kp.pendingOutput
	kp.pendingOutput = nil
	return out
}

func (kp *KittyPassthrough) allocateHostID() uint32 {
	id := kp.nextHostID
	kp.nextHostID++
	if kp.nextHostID == 0 {
		kp.nextHostID = 1
	}
	return id
}

// findImage returns the image with the ID, or the newest one with the number if
// there is no ID.
func (kp *KittyPassthrough) findImage(windowID string, id, number uint32) *kittyImage {
	for _, img := range slices.Backward(kp.images[windowID]) {
		if id != 0 && img.guestID == id || id == 0 && number != 0 && img.number == number {
			return img
		}
	}
	return nil
}

const (
	maxKittyImageSize = 4 << 20
	maxKittyCells     = 4096 // columns or rows of a placement
)

// ForwardCommand processes a Kitty graphics command from a child terminal.
// ptyInput is called to send responses back to the child PTY.
func (kp *KittyPassthrough) ForwardCommand(
	cmd *KittyCommand,
	rawData []byte,
	windowID string,
	cols, rows int, // size of the terminal
	cursorX, cursorY int,
	linesScrolled int,
	isAltScreen bool,
	ptyInput func([]byte),
) *PlacementResult {
	kp.mu.Lock()
	defer kp.mu.Unlock()

	if !kp.enabled {
		return nil
	}

	// Filter out echoed responses to prevent feedback loops. In the middle of
	// an image it is image data, whatever it looks like.
	if cmd.Action == KittyActionTransmit && kp.pendingDirect[windowID] == nil && isKittyResponse(cmd.Data) {
		return nil
	}

	kittyPassDbg("ForwardCommand: action=%c imageID=%d medium=%c format=%d width=%d height=%d rows=%d cols=%d compression=%c more=%v filePath=%q dataLen=%d",
		byte(cmd.Action), cmd.ImageID, byte(cmd.Medium), cmd.Format,
		cmd.Width, cmd.Height, cmd.Rows, cmd.Columns, byte(cmd.Compression), cmd.More, cmd.FilePath, len(cmd.Data))

	// Terminal output has no authenticated association with local paths.
	// Unsupported transports receive an error so clients can fall back to direct.
	if cmd.Medium == 0 {
		cmd.Medium = KittyMediumDirect
	}
	if cmd.Medium != KittyMediumDirect {
		if ptyInput != nil && cmd.Quiet != 2 {
			ptyInput(BuildKittyResponse(false, cmd.ImageID, "ENOTSUPPORTED"))
		}
		return nil
	}
	if cmd.Width < 0 || cmd.Height < 0 || cmd.Width > 16384 || cmd.Height > 16384 || (cmd.Width > 0 && cmd.Height > 0 && int64(cmd.Width)*int64(cmd.Height) > 16<<20) || cmd.Rows < 0 || cmd.Columns < 0 || cmd.Rows > maxKittyCells || cmd.Columns > maxKittyCells {
		if ptyInput != nil && cmd.Quiet != 2 {
			ptyInput(BuildKittyResponse(false, cmd.ImageID, "EINVAL:image dimensions exceed limits"))
		}
		return nil
	}

	switch cmd.Action {
	case KittyActionQuery:
		resp := BuildKittyResponse(true, cmd.ImageID, "")
		kittyPassDbg("ForwardCommand: query imageID=%d, sending response (%d bytes): %q", cmd.ImageID, len(resp), resp)
		if ptyInput != nil {
			ptyInput(resp)
		}
		return nil

	case KittyActionTransmit, KittyActionTransmitPlace:
		if cmd = kp.collectChunks(cmd, windowID); cmd == nil {
			return nil
		}
		img := kp.transmit(cmd, windowID)
		if cmd.Action == KittyActionTransmit {
			return nil
		}
		return kp.place(cmd, img, windowID, cols, rows, cursorX, cursorY, linesScrolled, isAltScreen)

	case KittyActionPlace:
		img := kp.findImage(windowID, cmd.ImageID, cmd.ImageNumber)
		if img == nil {
			return nil
		}
		return kp.place(cmd, img, windowID, cols, rows, cursorX, cursorY, linesScrolled, isAltScreen)

	case KittyActionDelete:
		kp.forwardDelete(cmd, windowID, cursorX, cursorY, linesScrolled, isAltScreen)
		return nil
	}

	return nil
}

// collectChunks returns the command for an image once all its data is there.
// Only the first chunk says what the image is and what to do with it.
func (kp *KittyPassthrough) collectChunks(chunk *KittyCommand, windowID string) *KittyCommand {
	cmd := kp.pendingDirect[windowID]
	delete(kp.pendingDirect, windowID)
	if cmd == nil {
		first := *chunk
		first.Data = nil
		cmd = &first
	}
	if len(chunk.Data) > maxKittyImageSize-len(cmd.Data) {
		return nil
	}
	cmd.Data = append(cmd.Data, chunk.Data...)
	if chunk.More {
		kp.pendingDirect[windowID] = cmd
		return nil
	}
	if len(cmd.Data) == 0 {
		return nil
	}
	return cmd
}

// transmit sends an image to the host terminal, under an ID of its own because
// the programs in other windows may use the same one.
func (kp *KittyPassthrough) transmit(cmd *KittyCommand, windowID string) *kittyImage {
	img := &kittyImage{
		guestID: cmd.ImageID, number: cmd.ImageNumber, hostID: kp.allocateHostID(),
		width: cmd.Width, height: cmd.Height,
	}
	encoded := base64.StdEncoding.EncodeToString(cmd.Data)

	// Transmit in chunks (4096 byte limit per chunk).
	// Only include transmission params (a, i, f, s, v, o) — NOT placement
	// params (c, r, x, y, w, h, z). Placement is done separately via placeOne.
	const chunkSize = 4096
	for i := 0; i < len(encoded); i += chunkSize {
		end := i + chunkSize
		if end > len(encoded) {
			end = len(encoded)
		}
		chunk := encoded[i:end]
		more := end < len(encoded)

		var buf bytes.Buffer
		buf.WriteString("\x1b_G")
		if i == 0 {
			fmt.Fprintf(&buf, "a=t,i=%d,f=%d,q=2",
				img.hostID, cmd.Format)
			if cmd.Width > 0 {
				fmt.Fprintf(&buf, ",s=%d", cmd.Width)
			}
			if cmd.Height > 0 {
				fmt.Fprintf(&buf, ",v=%d", cmd.Height)
			}
			if cmd.Compression == KittyCompressionZlib {
				buf.WriteString(",o=z")
			}
		} else {
			fmt.Fprintf(&buf, "i=%d,q=2", img.hostID)
		}
		if more {
			buf.WriteString(",m=1")
		}
		buf.WriteByte(';')
		buf.WriteString(chunk)
		buf.WriteString("\x1b\\")
		kp.pendingOutput = append(kp.pendingOutput, buf.Bytes()...)
	}

	// It replaces the image that had its ID.
	if old := kp.findImage(windowID, cmd.ImageID, 0); old != nil {
		kp.deletePlacements(windowID, true, func(p *KittyPlacement) bool { return p.HostImageID == old.hostID }, old)
	}
	kp.images[windowID] = append(kp.images[windowID], img)
	return img
}

// placementSize returns the columns and rows of an image at the size a command
// asks for. The size is 0 if the command shows no part of the image.
func (kp *KittyPassthrough) placementSize(cmd *KittyCommand, img *kittyImage) (cols, rows int) {
	// Use fallback cell pixel sizes when the host terminal didn't report them
	// (e.g., over SSH).
	cellW, cellH := kp.cellPixelW, kp.cellPixelH
	if cellW <= 0 {
		cellW = 10 // reasonable default cell width
	}
	if cellH <= 0 {
		cellH = 20 // reasonable default cell height
	}
	cells := func(a, b int) int { return min((a+b-1)/b, maxKittyCells) }

	width, height := sourceSize(cmd.SourceX, cmd.SourceWidth, img.width), sourceSize(cmd.SourceY, cmd.SourceHeight, img.height)
	cols, rows = cmd.Columns, cmd.Rows
	switch {
	case cols > 0 && rows > 0:
	case width <= 0 || height <= 0:
		return 0, 0
	case cols > 0:
		rows = cells(cols*cellW*height, width*cellH)
	case rows > 0:
		cols = cells(rows*cellH*width, height*cellW)
	default:
		cols, rows = cells(width, cellW), cells(height, cellH)
	}
	return cols, rows
}

// sourceSize returns how much of the size pixels of an image a source rectangle
// shows that starts at offset, which is the rest of them if its size is 0.
func sourceSize(offset, rect, size int) int {
	if rest := size - offset; rect == 0 || rect > rest {
		return rest
	}
	return rect
}

// place records a placement at the cursor of the program.
func (kp *KittyPassthrough) place(
	cmd *KittyCommand, img *kittyImage, windowID string,
	cols, rows, cursorX, cursorY, linesScrolled int,
	isAltScreen bool,
) *PlacementResult {
	imgCols, imgRows := kp.placementSize(cmd, img)
	if imgCols <= 0 || imgRows <= 0 {
		return nil
	}

	// Cap to content area remaining from cursor position.
	// Without this, images placed near the bottom/right of a window overflow
	// the window borders, covering dock/menubar/other windows.
	displayCols := imgCols
	displayRows := imgRows
	if remainingCols := cols - cursorX; displayCols > remainingCols && remainingCols > 0 {
		displayCols = remainingCols
	}
	if remainingRows := rows - cursorY; displayRows > remainingRows && remainingRows > 0 {
		displayRows = remainingRows
	}

	// Track placement — but DON'T place immediately. Cursor injection
	// (imgRows newlines) happens AFTER this function returns, which may
	// cause the emulator to scroll. If we placed now, the image would
	// appear at the pre-scroll position for one frame, leaking outside
	// the window boundary. Instead, mark Hidden and let the next
	// refreshKittyPlacements (triggered by PtyOutputMsg after cursor
	// injection completes) compute the correct post-scroll position.

	// Calculate expected scrollback after cursor injection.
	// Cursor injection feeds imgRows newlines; each one that hits the
	// bottom row causes a scroll. If cursor is at row Y with content
	// height H, the number of scrolls is max(0, Y + imgRows - H + 1).
	expectedScrolls := cursorY + imgRows - rows + 1
	if expectedScrolls < 0 {
		expectedScrolls = 0
	}
	readyScrollback := linesScrolled + expectedScrolls
	// If CursorMove=1 (C=1), no cursor injection happens — show immediately.
	// The alternate screen has no scrollback to wait for.
	if cmd.CursorMove == 1 || isAltScreen {
		readyScrollback = 0
	}

	p := &KittyPlacement{
		GuestImageID: img.guestID,
		HostImageID:  img.hostID,
		PlacementID:  cmd.PlacementID,
		WindowID:     windowID,
		GuestX:       cursorX,
		AbsoluteLine: linesScrolled + cursorY,
		HostX:        -1, HostY: -1, // will be set by refresh
		Cols: imgCols, Rows: imgRows, DisplayRows: displayRows,
		MaxShowable: displayRows, MaxShowableCols: displayCols,
		PixelWidth: img.width, PixelHeight: img.height,
		SourceX: cmd.SourceX, SourceY: cmd.SourceY,
		SourceWidth: cmd.SourceWidth, SourceHeight: cmd.SourceHeight,
		XOffset: cmd.XOffset, YOffset: cmd.YOffset,
		ZIndex: cmd.ZIndex, Virtual: cmd.Virtual,
		IsAltScreen:     isAltScreen,
		Hidden:          true, // deferred — refresh will show it
		ReadyScrollback: readyScrollback,
	}
	if old := kp.findPlacement(windowID, img, cmd.PlacementID); old != nil {
		// The same placement again: the host terminal moves it.
		p.HostPlacementID, p.Hidden = old.HostPlacementID, old.Hidden
	} else {
		p.HostPlacementID = kp.allocateHostID()
	}
	if kp.placements[windowID] == nil {
		kp.placements[windowID] = make(map[uint32]*KittyPlacement)
	}
	kp.placements[windowID][p.HostPlacementID] = p
	// Players send every frame of a video as a new image without an ID.
	kp.deletePlacements(windowID, false, func(old *KittyPlacement) bool {
		return old.GuestImageID == 0 && old != p && p.covers(old)
	})
	kittyPassDbg("place: deferred hostID=%d imgPx=%dx%d cells=%dx%d absLine=%d scrollback=%d cursorY=%d",
		img.hostID, img.width, img.height, imgCols, imgRows,
		p.AbsoluteLine, linesScrolled, cursorY)
	// Return full imgRows for cursor injection. The real terminal
	// advances the cursor by the entire image height (scrolling if
	// needed). displayRows caps the visual placement but the emulator
	// must match the real terminal's cursor behavior.
	return &PlacementResult{Rows: imgRows, Cols: displayCols, CursorMove: cmd.CursorMove}
}

// findPlacement returns the placement of an image that has the placement ID.
func (kp *KittyPassthrough) findPlacement(windowID string, img *kittyImage, placementID uint32) *KittyPlacement {
	if placementID == 0 {
		return nil
	}
	for _, p := range kp.placements[windowID] {
		if p.HostImageID == img.hostID && p.PlacementID == placementID {
			return p
		}
	}
	return nil
}

// covers reports whether p takes up all the cells of old.
func (p *KittyPlacement) covers(old *KittyPlacement) bool {
	return p.IsAltScreen == old.IsAltScreen &&
		p.GuestX <= old.GuestX && old.GuestX+old.Cols <= p.GuestX+p.Cols &&
		p.AbsoluteLine <= old.AbsoluteLine && old.AbsoluteLine+old.Rows <= p.AbsoluteLine+p.Rows
}

func (kp *KittyPassthrough) forwardDelete(cmd *KittyCommand, windowID string, cursorX, cursorY, linesScrolled int, isAltScreen bool) {
	kittyPassDbg("forwardDelete: windowID=%s delete=%c(%d) imageID=%d placementID=%d placementsBefore=%d",
		windowID, byte(cmd.Delete), int(cmd.Delete), cmd.ImageID, cmd.PlacementID, len(kp.placements[windowID]))
	// Any delete command aborts an unfinished upload.
	delete(kp.pendingDirect, windowID)

	target := cmd.Delete
	free := target >= 'A' && target <= 'Z'
	if free {
		target += 'a' - 'A'
	}

	x, line := cmd.SourceX-1, linesScrolled+cmd.SourceY-1
	if target == KittyDeleteAtCursor {
		x, line = cursorX, linesScrolled+cursorY
	}
	atColumn := func(p *KittyPlacement) bool { return p.GuestX <= x && x < p.GuestX+p.Cols }
	atRow := func(p *KittyPlacement) bool { return p.AbsoluteLine <= line && line < p.AbsoluteLine+p.Rows }

	var images []*kittyImage
	var match func(*KittyPlacement) bool
	switch target {
	case KittyDeleteAll, 0:
		match = func(p *KittyPlacement) bool { return p.AbsoluteLine+p.Rows > linesScrolled }
	case KittyDeleteByID, KittyDeleteByNumber:
		id, number := cmd.ImageID, uint32(0)
		if target == KittyDeleteByNumber {
			id, number = 0, cmd.ImageNumber
		}
		img := kp.findImage(windowID, id, number)
		if img == nil {
			return
		}
		images = append(images, img)
		match = func(p *KittyPlacement) bool {
			return p.HostImageID == img.hostID && (cmd.PlacementID == 0 || p.PlacementID == cmd.PlacementID)
		}
	case KittyDeleteByIDRange:
		inRange := func(id uint32) bool { return id != 0 && cmd.SourceX <= int(id) && int(id) <= cmd.SourceY }
		for _, img := range kp.images[windowID] {
			if inRange(img.guestID) {
				images = append(images, img)
			}
		}
		match = func(p *KittyPlacement) bool { return inRange(p.GuestImageID) }
	case KittyDeleteAtCursor, KittyDeleteAtCell:
		match = func(p *KittyPlacement) bool { return atColumn(p) && atRow(p) }
	case KittyDeleteAtCellZ:
		match = func(p *KittyPlacement) bool { return atColumn(p) && atRow(p) && p.ZIndex == cmd.ZIndex }
	case KittyDeleteAtColumn:
		match = atColumn
	case KittyDeleteAtRow:
		match = atRow
	case KittyDeleteByZIndex:
		match = func(p *KittyPlacement) bool { return p.ZIndex == cmd.ZIndex }
	default:
		return
	}
	kp.deletePlacements(windowID, free, func(p *KittyPlacement) bool {
		return p.IsAltScreen == isAltScreen && match(p)
	}, images...)
}

// deletePlacements deletes the placements of a window that match. An image that
// has no placement left is freed if free is set, or if its program can not show
// it again because it has no ID. The same goes for the given images.
func (kp *KittyPassthrough) deletePlacements(windowID string, free bool, match func(*KittyPlacement) bool, images ...*kittyImage) {
	placements := kp.placements[windowID]
	unused := make(map[uint32]bool) // by host image ID
	for _, img := range images {
		unused[img.hostID] = true
	}
	var visible []*KittyPlacement
	for id, p := range placements {
		if !match(p) {
			continue
		}
		delete(placements, id)
		unused[p.HostImageID] = true
		if !p.Hidden {
			visible = append(visible, p)
		}
	}
	if len(unused) == 0 {
		return
	}
	for _, p := range placements {
		delete(unused, p.HostImageID)
	}
	kp.images[windowID] = slices.DeleteFunc(kp.images[windowID], func(img *kittyImage) bool {
		if !unused[img.hostID] || !free && (img.guestID != 0 || img.number != 0) {
			delete(unused, img.hostID)
			return false
		}
		kp.freeImage(img)
		return true
	})
	for _, p := range visible {
		if !unused[p.HostImageID] { // not gone with its image
			kp.removePlacement(p)
		}
	}
}

// removePlacement takes a placement off the screen of the host terminal but
// keeps the image data in its memory. Used for hide operations (scroll
// off-screen, alt-screen).
func (kp *KittyPassthrough) removePlacement(p *KittyPlacement) {
	kp.pendingOutput = fmt.Appendf(kp.pendingOutput, "\x1b_Ga=d,d=i,i=%d,p=%d,q=2\x1b\\", p.HostImageID, p.HostPlacementID)
}

// removeAllVisiblePlacements sends a single d=a command to delete ALL visible
// placements on screen while keeping image data in host memory. Much faster
// than per-image removePlacement when hiding everything (drag, overlays).
func (kp *KittyPassthrough) removeAllVisiblePlacements() {
	kp.pendingOutput = append(kp.pendingOutput, []byte("\x1b_Ga=d,d=a,q=2\x1b\\")...)
}

// freeImage deletes an image and all its placements from the host terminal.
func (kp *KittyPassthrough) freeImage(img *kittyImage) {
	kp.pendingOutput = fmt.Appendf(kp.pendingOutput, "\x1b_Ga=d,d=I,i=%d,q=2\x1b\\", img.hostID)
}

func (kp *KittyPassthrough) placeOne(p *KittyPlacement) {
	kp.pendingOutput = append(kp.pendingOutput, placeCommand(p)...)
}

// placeCommand returns what shows an image in its place, or moves it there.
func placeCommand(p *KittyPlacement) []byte {
	kittyPassDbg("placeOne: hostID=%d at (%d,%d) rows=%d displayRows=%d maxShowable=%d clipTop=%d pixH=%d",
		p.HostImageID, p.HostX, p.HostY, p.Rows, p.DisplayRows, p.MaxShowable, p.ClipTop, p.PixelHeight)

	var buf bytes.Buffer
	// Position cursor at image location. The app restores it after the output.
	fmt.Fprintf(&buf, "\x1b[%d;%dH", p.HostY+1, p.HostX+1)
	buf.WriteString("\x1b_G")
	fmt.Fprintf(&buf, "a=p,i=%d,p=%d", p.HostImageID, p.HostPlacementID)

	visibleRows := p.MaxShowable
	if visibleRows <= 0 {
		visibleRows = p.DisplayRows
	}
	if visibleRows <= 0 {
		visibleRows = p.Rows
	}
	if visibleRows <= 0 {
		visibleRows = 1
	}
	visibleCols := p.MaxShowableCols
	if visibleCols <= 0 {
		visibleCols = p.Cols
	}
	if visibleCols > 0 {
		fmt.Fprintf(&buf, ",c=%d", visibleCols)
	}
	if visibleRows > 0 {
		fmt.Fprintf(&buf, ",r=%d", visibleRows)
	}

	// Source rect clipping — only narrow the part of the image that the
	// program wants to show when actual clipping is needed (image partially
	// scrolled off top/bottom, or column-clipped). Otherwise let the terminal
	// scale that part to fit c/r cells, avoiding rounding-error distortion.
	x, y, w, h := p.SourceX, p.SourceY, p.SourceWidth, p.SourceHeight
	if p.ClipTop > 0 || visibleRows < p.Rows {
		height := sourceSize(p.SourceY, p.SourceHeight, p.PixelHeight)
		y += p.ClipTop * height / p.Rows
		h = max(1, visibleRows*height/p.Rows)
	}
	if visibleCols > 0 && visibleCols < p.Cols {
		w = max(1, visibleCols*sourceSize(p.SourceX, p.SourceWidth, p.PixelWidth)/p.Cols)
	}
	if x > 0 {
		fmt.Fprintf(&buf, ",x=%d", x)
	}
	if y > 0 {
		fmt.Fprintf(&buf, ",y=%d", y)
	}
	if w > 0 {
		fmt.Fprintf(&buf, ",w=%d", w)
	}
	if h > 0 {
		fmt.Fprintf(&buf, ",h=%d", h)
	}

	// In passthrough mode, our renderer fills every cell with background color.
	// Images at z=0 (default, behind text) would be hidden behind the fill.
	// Force a positive z-index so images render above the text layer.
	zIdx := p.ZIndex
	if zIdx <= 0 {
		zIdx = 10
	}
	fmt.Fprintf(&buf, ",z=%d", zIdx)
	// C=1: do not move cursor after placement. Our frame renderer handles
	// all cursor positioning via tea.Raw — letting the terminal move the
	// cursor would corrupt the next frame's positioning.
	buf.WriteString(",C=1,q=2\x1b\\")
	return buf.Bytes()
}

// KeepImages returns a frame for the host terminal that leaves the images as they are.
//
// CSI 2 J removes all images from the memory of the terminal, also those that are hidden at the
// moment. CSI J at the top left corner, where Bubble Tea clears the screen, erases only text.
// If a frame scrolls a part of the screen, the terminal moves the images in there, too. They are
// placed again at its end: some terminals have images in cells, and drawing text removes them.
func (kp *KittyPassthrough) KeepImages(frame []byte) []byte {
	kp.mu.Lock()
	defer kp.mu.Unlock()
	if !kp.hasImages() {
		return frame
	}
	frame = bytes.ReplaceAll(frame,
		[]byte(ansi.CursorHomePosition+ansi.EraseEntireScreen), []byte(ansi.CursorHomePosition+ansi.EraseScreenBelow))
	if !movesImages(frame) {
		return frame
	}
	var images []byte
	for _, placements := range kp.placements {
		for _, p := range placements {
			if !p.Hidden {
				images = append(images, placeCommand(p)...)
			}
		}
	}
	if images == nil {
		return frame
	}
	frame, synced := bytes.CutSuffix(frame, []byte(ansi.ResetModeSynchronizedOutput))
	frame = slices.Concat(frame, []byte(ansi.SaveCursor), images, []byte(ansi.RestoreCursor))
	if synced {
		frame = append(frame, ansi.ResetModeSynchronizedOutput...)
	}
	return frame
}

func (kp *KittyPassthrough) hasImages() bool {
	for _, images := range kp.images {
		if len(images) > 0 {
			return true
		}
	}
	return false
}

// movesImages reports whether a frame scrolls or clears a part of the screen. Bubble Tea sets
// margins for it, or inserts, deletes or erases lines.
func movesImages(frame []byte) bool {
	for i := 0; ; {
		esc := bytes.IndexByte(frame[i:], '\x1b')
		if esc < 0 {
			return false
		}
		i += esc + 1
		if i == len(frame) || frame[i] != '[' {
			continue
		}
		for i++; i < len(frame) && (frame[i] == ';' || '0' <= frame[i] && frame[i] <= '9'); {
			i++
		}
		if i < len(frame) && strings.IndexByte("rSTLMJ", frame[i]) >= 0 {
			return true
		}
	}
}

// RefreshAllPlacements updates image visibility and positions based on current window state.
func (kp *KittyPassthrough) RefreshAllPlacements(getWindows func() map[string]*KittyWindowInfo) {
	kp.mu.Lock()
	defer kp.mu.Unlock()

	if !kp.enabled || len(kp.placements) == 0 {
		return
	}

	allWindows := getWindows()

	// Hide all images if any window is being manipulated (animation).
	for windowID := range kp.placements {
		if info := allWindows[windowID]; info != nil && info.IsManipulated {
			hasVisible := false
			for _, placements := range kp.placements {
				for _, p := range placements {
					if !p.Hidden {
						p.Hidden = true
						hasVisible = true
					}
				}
			}
			if hasVisible {
				kp.removeAllVisiblePlacements()
			}
			return
		}
	}

	for windowID, placements := range kp.placements {
		info := allWindows[windowID]
		if info == nil {
			// Window gone — delete all its images
			kp.clearWindow(windowID)
			continue
		}
		if !info.IsAltScreen {
			// The images on the alternate screen are gone once it is left
			kp.deletePlacements(windowID, true, func(p *KittyPlacement) bool { return p.IsAltScreen })
		}

		viewportTop := info.LinesScrolled - info.ScrollOffset
		viewportHeight := info.ContentHeight
		viewportWidth := info.ContentWidth

		for _, p := range placements {
			// Alt screen mismatch
			if info.IsAltScreen != p.IsAltScreen {
				if !p.Hidden {
					kp.removePlacement(p)
					p.Hidden = true
				}
				continue
			}

			relativeY := p.AbsoluteLine - viewportTop
			fullBottom := relativeY + p.Rows
			fullRight := p.GuestX + p.Cols

			visible := info.Visible &&
				relativeY < viewportHeight && fullBottom > 0 &&
				p.GuestX < viewportWidth && fullRight > 0

			clipTop := 0
			clipBottom := 0
			if visible {
				if relativeY < 0 {
					clipTop = -relativeY
				}
				if fullBottom > viewportHeight {
					clipBottom = fullBottom - viewportHeight
				}
			}

			maxRows := p.Rows - clipTop - clipBottom
			if maxRows <= 0 {
				maxRows = 1
			}
			if maxRows > viewportHeight {
				maxRows = viewportHeight
			}

			// Cap columns to viewport width (image may be wider than tiled window)
			maxCols := p.Cols
			if fullRight > viewportWidth {
				maxCols = viewportWidth - p.GuestX
			}
			if maxCols <= 0 {
				visible = false // completely clipped horizontally
			}
			if maxCols > viewportWidth {
				maxCols = viewportWidth
			}

			actualY := relativeY
			if clipTop > 0 {
				actualY = 0
			}
			newHostX := info.WindowX + info.ContentOffX + p.GuestX
			newHostY := info.WindowY + info.ContentOffY + actualY

			// Hide when position would be negative or window is off-screen
			if visible && (newHostX < 0 || newHostY < 0) {
				visible = false
			}
			if visible && (info.WindowX < 0 || info.WindowY < 0) {
				visible = false
			}
			if visible {
				image := geometry.Rect{X: newHostX, Y: newHostY, Width: maxCols, Height: maxRows}
				visible = !slices.ContainsFunc(info.Above, image.Overlaps)
			}

			posChanged := newHostX != p.HostX || newHostY != p.HostY || clipTop != p.ClipTop || maxRows != p.MaxShowable || maxCols != p.MaxShowableCols
			if posChanged || !visible != p.Hidden {
				kittyPassDbg("refresh: hostID=%d absLine=%d vpTop=%d relY=%d actualY=%d visible=%v hidden=%v clipTop=%d maxRows=%d oldPos=(%d,%d) newPos=(%d,%d) scrollback=%d scrollOff=%d vpH=%d posChanged=%v",
					p.HostImageID, p.AbsoluteLine, viewportTop, relativeY, actualY, visible, p.Hidden,
					clipTop, maxRows, p.HostX, p.HostY, newHostX, newHostY,
					info.LinesScrolled, info.ScrollOffset, viewportHeight, posChanged)
			}

			if !visible {
				if !p.Hidden {
					kittyPassDbg("refresh: HIDE hostID=%d (fullBottom=%d vpH=%d)", p.HostImageID, fullBottom, viewportHeight)
					kp.removePlacement(p)
					p.Hidden = true
				}
			} else if p.Hidden {
				// Don't show until cursor injection scrolling is complete.
				// ReadyScrollback is the expected linesScrolled after all
				// cursor injection newlines have been processed.
				if p.ReadyScrollback > 0 && info.LinesScrolled < p.ReadyScrollback {
					kittyPassDbg("refresh: DEFER hostID=%d scrollback=%d < ready=%d",
						p.HostImageID, info.LinesScrolled, p.ReadyScrollback)
					continue
				}
				// Was hidden, now visible — place it
				kittyPassDbg("refresh: SHOW hostID=%d at (%d,%d) scrollback=%d ready=%d",
					p.HostImageID, newHostX, newHostY, info.LinesScrolled, p.ReadyScrollback)
				p.HostX = newHostX
				p.HostY = newHostY
				p.ClipTop = clipTop
				p.MaxShowable = maxRows
				p.MaxShowableCols = maxCols
				kp.placeOne(p)
				p.Hidden = false
				p.ShownAt = time.Now()
			} else if newHostX != p.HostX || newHostY != p.HostY ||
				clipTop != p.ClipTop || maxRows != p.MaxShowable ||
				maxCols != p.MaxShowableCols {
				// Position or clipping changed — re-place atomically (no pre-delete).
				kittyPassDbg("refresh: MOVE hostID=%d from (%d,%d) to (%d,%d) clip %d→%d rows %d→%d",
					p.HostImageID, p.HostX, p.HostY, newHostX, newHostY, p.ClipTop, clipTop, p.MaxShowable, maxRows)
				p.HostX = newHostX
				p.HostY = newHostY
				p.ClipTop = clipTop
				p.MaxShowable = maxRows
				p.MaxShowableCols = maxCols
				kp.placeOne(p)
			}
			// else: position unchanged, do nothing
		}
	}
}

// HideAllPlacements temporarily hides all visible placements. Used when
// overlays (modals, dialogs, launcher) are active or during drag — images
// at z=10 render above the text layer and would cover UI overlays.
// Uses a single d=a command to remove all visible placements from screen
// while keeping image data in host memory for re-placement.
func (kp *KittyPassthrough) HideAllPlacements() {
	kp.mu.Lock()
	defer kp.mu.Unlock()
	hasVisible := false
	for _, placements := range kp.placements {
		for _, p := range placements {
			if !p.Hidden {
				p.Hidden = true
				hasVisible = true
			}
		}
	}
	if hasVisible {
		kp.removeAllVisiblePlacements()
	}
}

// ClearWindow removes all images of a window (e.g., on close).
func (kp *KittyPassthrough) ClearWindow(windowID string) {
	kp.mu.Lock()
	defer kp.mu.Unlock()
	kp.clearWindow(windowID)
}

func (kp *KittyPassthrough) clearWindow(windowID string) {
	for _, img := range kp.images[windowID] {
		kp.freeImage(img)
	}
	delete(kp.images, windowID)
	delete(kp.placements, windowID)
	delete(kp.pendingDirect, windowID)
}

// ClearScreen removes the placements on the main or the alternate screen of a
// window, after the program cleared it.
func (kp *KittyPassthrough) ClearScreen(windowID string, alt bool) {
	kp.mu.Lock()
	defer kp.mu.Unlock()
	kp.deletePlacements(windowID, true, func(p *KittyPlacement) bool { return p.IsAltScreen == alt })
}

// HasPlacements returns true if any placements exist.
func (kp *KittyPassthrough) HasPlacements() bool {
	kp.mu.Lock()
	defer kp.mu.Unlock()
	for _, p := range kp.placements {
		if len(p) > 0 {
			return true
		}
	}
	return false
}

// PruneStalePlacements walks all stored placements and calls isStale for
// each. When isStale returns true the placement's image is evicted from
// the cache AND a delete APC is queued to pending output.
//
// Used to clean up images left behind by tools (like yazi) that switch
// from image preview to text preview without issuing an explicit Kitty
// delete (a=d).
//
// isStale is called with the lock held, so it must not call back into
// this passthrough. Only call it while holding the BT main goroutine.
func (kp *KittyPassthrough) PruneStalePlacements(isStale func(windowID string, p *KittyPlacement) bool) {
	kp.mu.Lock()
	defer kp.mu.Unlock()
	for winID := range kp.placements {
		kp.deletePlacements(winID, true, func(p *KittyPlacement) bool { return isStale(winID, p) })
	}
}
