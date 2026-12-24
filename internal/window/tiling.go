package window

import (
	"slices"
	"sort"

	"github.com/icex/termdesk/pkg/geometry"
)

// MoveStep is the number of cells to nudge a window per keypress.
const MoveStep = 4

// ResizeStepW is the number of cells to grow/shrink window width per keypress.
const ResizeStepW = 4

// ResizeStepH is the number of cells to grow/shrink window height per keypress.
const ResizeStepH = 2

// minTileWidth has room for the buttons and the start of the title.
const minTileWidth = 20

// SnapLeft positions the window to fill the left half of the work area.
func SnapLeft(w *Window, workArea geometry.Rect) { snapTo(w, SnapLeftHalf, workArea) }

// SnapRight positions the window to fill the right half of the work area.
func SnapRight(w *Window, workArea geometry.Rect) { snapTo(w, SnapRightHalf, workArea) }

// SnapTop positions the window to fill the top half of the work area.
func SnapTop(w *Window, workArea geometry.Rect) { snapTo(w, SnapTopHalf, workArea) }

// SnapBottom positions the window to fill the bottom half of the work area.
func SnapBottom(w *Window, workArea geometry.Rect) { snapTo(w, SnapBottomHalf, workArea) }

func snapTo(w *Window, edge SnapEdge, workArea geometry.Rect) {
	unpin(w)
	w.Snap = edge
	w.Rect = SnapRect(w, edge, workArea)
}

// SnapRect returns the rect w occupies in workArea when it is snapped to edge.
// SnapNone returns workArea unchanged.
func SnapRect(w *Window, edge SnapEdge, workArea geometry.Rect) geometry.Rect {
	var x, y int
	r := workArea
	switch edge {
	case SnapLeftHalf:
		x, r.Width = placeTile(0, 2, r.Width, minTileWidth)
	case SnapRightHalf:
		x, r.Width = placeTile(1, 2, r.Width, minTileWidth)
	case SnapTopHalf:
		y, r.Height = placeTile(0, 2, r.Height, w.minHeight())
	case SnapBottomHalf:
		y, r.Height = placeTile(1, 2, r.Height, w.minHeight())
	}
	return r.Move(x, y)
}

// placeTile returns where tile i of n starts, and its size, when they share total
// cells. Tiles that would be smaller than minSize overlap evenly instead.
func placeTile(i, n, total, minSize int) (start, size int) {
	size = total / n
	if size < minSize && n > 1 {
		size = min(minSize, total)
		return i * (total - size) / (n - 1), size
	}
	start = i * size
	if i == n-1 {
		size = total - start // the last one gets what is left
	}
	return start, size
}

// minTileHeight returns the height with which all of the windows can be used.
func minTileHeight(windows []*Window) int {
	height := 0
	for _, w := range windows {
		height = max(height, w.minHeight())
	}
	return height
}

// unpin drops maximize and snap state before the window is placed freely.
func unpin(w *Window) {
	w.PreMaxRect = nil
	w.AutoMaximized = false
	w.Snap = SnapNone
}

// Maximize expands the window to fill the entire work area.
// Saves the current rect for later restore.
func Maximize(w *Window, workArea geometry.Rect) {
	if w.IsMaximized() {
		return // already maximized
	}
	prev := w.Rect
	w.PreMaxRect = &prev
	w.Rect = workArea
}

// Restore returns the window to its pre-maximize size, or back to its snap
// position (recomputed for workArea) if it was snapped before maximizing.
func Restore(w *Window, workArea geometry.Rect) {
	if w.PreMaxRect != nil {
		w.Rect = *w.PreMaxRect
		w.PreMaxRect = nil
	}
	w.AutoMaximized = false
	if w.Snap != SnapNone {
		w.Rect = SnapRect(w, w.Snap, workArea)
	}
}

// ToggleMaximize toggles between maximized and restored state. A window that
// is only auto-maximized (screen too small) becomes explicitly maximized
// instead, so it stays full-size when the screen grows again.
func ToggleMaximize(w *Window, workArea geometry.Rect) {
	switch {
	case w.AutoMaximized:
		w.AutoMaximized = false
	case w.IsMaximized():
		Restore(w, workArea)
	default:
		Maximize(w, workArea)
	}
}

// Enlarge gives a window the size that it needs to be used. Older versions left
// tiles without any height when there were too many, also in the saved workspace.
func (w *Window) Enlarge() {
	if w.Resizable {
		w.Rect.Width = max(w.Rect.Width, minTileWidth)
		w.Rect.Height = max(w.Rect.Height, w.minHeight())
	}
}

// Fit places the window for workArea according to its layout state:
// maximized windows fill it, snapped windows take their half, and free
// windows are shrunk/moved to stay inside it.
func Fit(w *Window, workArea geometry.Rect) {
	switch {
	case w.IsMaximized():
		w.Rect = workArea
	case w.Snap != SnapNone:
		w.Rect = SnapRect(w, w.Snap, workArea)
	default:
		w.Enlarge()
		r := &w.Rect
		r.Width = min(r.Width, workArea.Width)
		r.Height = min(r.Height, workArea.Height)
		r.X = max(min(r.X, workArea.X+workArea.Width-r.Width), workArea.X)
		r.Y = max(min(r.Y, workArea.Y+workArea.Height-r.Height), workArea.Y)
	}
}

// TileAll arranges all visible windows in a grid layout. Tiles that overlap change
// their order in windows, too, which are sorted from back to front.
func TileAll(windows []*Window, workArea geometry.Rect) {
	var visible []*Window
	for _, w := range windows {
		if w.Visible && !w.Minimized && w.Resizable {
			visible = append(visible, w)
		}
	}
	n := len(visible)
	if n == 0 {
		return
	}
	// Sort by ID for deterministic positioning across detach/attach cycles.
	sort.Slice(visible, func(i, j int) bool { return visible[i].ID < visible[j].ID })

	// Calculate grid dimensions
	cols := 1
	rows := 1
	for cols*rows < n {
		if cols <= rows {
			cols++
		} else {
			rows++
		}
	}

	minH := minTileHeight(visible)
	for i, w := range visible {
		unpin(w)
		x, width := placeTile(i%cols, cols, workArea.Width, minTileWidth)
		y, height := placeTile(i/cols, rows, workArea.Height, minH)
		w.Rect = geometry.Rect{
			X:      workArea.X + x,
			Y:      workArea.Y + y,
			Width:  width,
			Height: height,
		}
	}
	stackTiles(windows, visible, cols)
}

// stackTiles changes the order of tiles that overlap, so that each of them can be
// seen. windows are sorted from back to front, tiles by their place, with cols of
// them in a row. The focused tile lies on top. Each of the others covers the end of
// the one before it, not its title.
func stackTiles(windows, tiles []*Window, cols int) {
	// gap returns how many cells are free between the first tile and tile i.
	gap := func(i int) int {
		if i >= len(tiles) {
			return 1
		}
		a, b := tiles[0].Rect, tiles[i].Rect
		return max(b.X-a.Right(), b.Y-a.Bottom())
	}
	if gap(1) >= 0 && gap(cols) >= 0 {
		return // they lie side by side
	}
	top := slices.IndexFunc(tiles, func(w *Window) bool { return w.Focused })
	if top < 0 {
		top = len(tiles) - 1
	}
	order := slices.Concat(tiles[:top], tiles[top+1:], tiles[top:top+1])
	if cols > 2 && gap(2) <= 0 || gap(2*cols) <= 0 {
		// The tile after the focused one would disappear between that and the next.
		// So from there on each covers the start of the next one.
		slices.Reverse(order[top : len(order)-1])
	}
	for i, w := range windows {
		if slices.Contains(tiles, w) {
			windows[i], order = order[0], order[1:]
		}
	}
	if w := tiles[top]; w.Focused {
		// Above windows of a fixed size, too.
		i := slices.Index(windows, w)
		copy(windows[i:], windows[i+1:])
		windows[len(windows)-1] = w
	}
}

// MoveWindow nudges the window by (dx, dy) and clamps within the work area.
func MoveWindow(w *Window, dx, dy int, workArea geometry.Rect) {
	unpin(w)
	w.Rect = w.Rect.Move(dx, dy).Clamp(workArea)
}

// ResizeWindow adjusts the window size by (dw, dh), enforcing minimums and work area bounds.
func ResizeWindow(w *Window, dw, dh int, workArea geometry.Rect) {
	unpin(w)
	newW := w.Rect.Width + dw
	newH := w.Rect.Height + dh
	if newW < MinWindowWidth {
		newW = MinWindowWidth
	}
	if newH < MinWindowHeight {
		newH = MinWindowHeight
	}
	if newW > workArea.Width {
		newW = workArea.Width
	}
	if newH > workArea.Height {
		newH = workArea.Height
	}
	w.Rect.Width = newW
	w.Rect.Height = newH
	w.Rect = w.Rect.Clamp(workArea)
}

// CenterWindow positions the window at ~60%x70% of the work area, centered.
func CenterWindow(w *Window, workArea geometry.Rect) {
	unpin(w)
	cw := workArea.Width * 60 / 100
	ch := workArea.Height * 70 / 100
	if cw < MinWindowWidth {
		cw = MinWindowWidth
	}
	if ch < MinWindowHeight {
		ch = MinWindowHeight
	}
	if cw > workArea.Width {
		cw = workArea.Width
	}
	if ch > workArea.Height {
		ch = workArea.Height
	}
	w.Rect = geometry.Rect{
		X:      workArea.X + (workArea.Width-cw)/2,
		Y:      workArea.Y + (workArea.Height-ch)/2,
		Width:  cw,
		Height: ch,
	}
}

// TileColumns arranges all visible, non-minimized, resizable windows in side-by-side columns.
// Like TileAll it can change their order.
func TileColumns(windows []*Window, workArea geometry.Rect) {
	var visible []*Window
	for _, w := range windows {
		if w.Visible && !w.Minimized && w.Resizable {
			visible = append(visible, w)
		}
	}
	n := len(visible)
	if n == 0 {
		return
	}
	// Sort by ID for deterministic positioning across detach/attach cycles.
	sort.Slice(visible, func(i, j int) bool { return visible[i].ID < visible[j].ID })
	for i, w := range visible {
		unpin(w)
		x, width := placeTile(i, n, workArea.Width, minTileWidth)
		w.Rect = geometry.Rect{
			X:      workArea.X + x,
			Y:      workArea.Y,
			Width:  width,
			Height: workArea.Height,
		}
	}
	stackTiles(windows, visible, n)
}

// TileRows arranges all visible, non-minimized, resizable windows stacked in horizontal rows.
// Like TileAll it can change their order.
func TileRows(windows []*Window, workArea geometry.Rect) {
	var visible []*Window
	for _, w := range windows {
		if w.Visible && !w.Minimized && w.Resizable {
			visible = append(visible, w)
		}
	}
	n := len(visible)
	if n == 0 {
		return
	}
	// Sort by ID for deterministic positioning across detach/attach cycles.
	sort.Slice(visible, func(i, j int) bool { return visible[i].ID < visible[j].ID })
	minH := minTileHeight(visible)
	for i, w := range visible {
		unpin(w)
		y, height := placeTile(i, n, workArea.Height, minH)
		w.Rect = geometry.Rect{
			X:      workArea.X,
			Y:      workArea.Y + y,
			Width:  workArea.Width,
			Height: height,
		}
	}
	stackTiles(windows, visible, 1)
}

// MaximizeAll maximizes all visible, non-minimized, resizable windows to fill the work area.
// Fixed-size (non-resizable) windows are left untouched.
func MaximizeAll(windows []*Window, workArea geometry.Rect) {
	for _, w := range windows {
		if w.Visible && !w.Minimized && w.Resizable {
			if !w.IsMaximized() {
				prev := w.Rect
				w.PreMaxRect = &prev
			}
			w.AutoMaximized = false
			w.Rect = workArea
		}
	}
}

// Cascade arranges windows in an overlapping diagonal layout.
func Cascade(windows []*Window, workArea geometry.Rect) {
	var visible []*Window
	for _, w := range windows {
		if w.Visible && !w.Minimized && w.Resizable {
			visible = append(visible, w)
		}
	}
	n := len(visible)
	if n == 0 {
		return
	}
	// Sort by ID for deterministic positioning across detach/attach cycles.
	sort.Slice(visible, func(i, j int) bool { return visible[i].ID < visible[j].ID })

	cw := workArea.Width * 60 / 100
	ch := workArea.Height * 70 / 100
	if cw < MinWindowWidth {
		cw = MinWindowWidth
	}
	if ch < MinWindowHeight {
		ch = MinWindowHeight
	}

	const offsetX = 3
	const offsetY = 2

	maxX := workArea.X + workArea.Width - cw
	maxY := workArea.Y + workArea.Height - ch

	for i, w := range visible {
		unpin(w)
		x := workArea.X + i*offsetX
		y := workArea.Y + i*offsetY
		if maxX > workArea.X {
			x = workArea.X + (i*offsetX)%(maxX-workArea.X+1)
		} else {
			x = workArea.X
		}
		if maxY > workArea.Y {
			y = workArea.Y + (i*offsetY)%(maxY-workArea.Y+1)
		} else {
			y = workArea.Y
		}
		w.Rect = geometry.Rect{
			X:      x,
			Y:      y,
			Width:  cw,
			Height: ch,
		}
	}
}
