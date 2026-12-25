package window

import (
	"cmp"
	"slices"
	"strings"

	"github.com/icex/termdesk/pkg/geometry"
)

// Manager manages all windows with z-ordering, focus, and hit testing.
type Manager struct {
	windows    []*Window // ordered by z-index (back to front)
	focused    string    // ID of focused window
	nextZIndex int
	bounds     geometry.Rect // available screen area
	reservedT  int           // reserved rows at top (menu bar)
	reservedB  int           // reserved rows at bottom (dock)
}

// NewManager creates a new window manager with the given screen bounds.
func NewManager(width, height int) *Manager {
	return &Manager{
		bounds: geometry.Rect{X: 0, Y: 0, Width: width, Height: height},
	}
}

// SetBounds updates the screen size.
func (m *Manager) SetBounds(width, height int) {
	m.bounds = geometry.Rect{X: 0, Y: 0, Width: width, Height: height}
}

// SetReserved sets the number of reserved rows at top and bottom.
func (m *Manager) SetReserved(top, bottom int) {
	m.reservedT = top
	m.reservedB = bottom
}

// ReservedBottom returns the number of reserved rows at the bottom.
func (m *Manager) ReservedBottom() int {
	return m.reservedB
}

// WorkArea returns the usable area after reserved space.
func (m *Manager) WorkArea() geometry.Rect {
	return geometry.Rect{
		X:      0,
		Y:      m.reservedT,
		Width:  m.bounds.Width,
		Height: m.bounds.Height - m.reservedT - m.reservedB,
	}
}

// AddWindow adds a window to the manager and brings it to front.
func (m *Manager) AddWindow(w *Window) {
	w.ZIndex = m.nextZIndex
	m.nextZIndex++
	if w.Order == 0 {
		w.Order = m.LastOrder() + 1
	}
	m.windows = append(m.windows, w)
	m.FocusWindow(w.ID)
}

// SetWindows replaces all windows. They keep their state, and their order from
// back to front.
func (m *Manager) SetWindows(windows []*Window) {
	m.windows, m.focused = windows, ""
	for _, w := range windows {
		m.nextZIndex = max(m.nextZIndex, w.ZIndex+1)
		if w.Order == 0 {
			w.Order = m.LastOrder() + 1
		}
		if w.Focused {
			m.focused = w.ID
		}
	}
}

// RemoveWindow removes a window by ID.
func (m *Manager) RemoveWindow(id string) {
	for i, w := range m.windows {
		if w.ID == id {
			m.windows = append(m.windows[:i], m.windows[i+1:]...)
			if m.focused == id {
				m.FocusNextVisible("")
			}
			return
		}
	}
}

// FocusWindow brings a window to the front and sets it as focused.
func (m *Manager) FocusWindow(id string) {
	targetIdx := slices.IndexFunc(m.windows, func(w *Window) bool { return w.ID == id })
	if targetIdx < 0 {
		return
	}
	for _, w := range m.windows {
		w.Focused = false
	}
	target := m.windows[targetIdx]

	// Move to end of slice (top of z-stack)
	if targetIdx < len(m.windows)-1 {
		m.windows = append(m.windows[:targetIdx], m.windows[targetIdx+1:]...)
		m.windows = append(m.windows, target)
	}

	target.Focused = true
	target.HasNotification = false
	target.HasBell = false
	target.HasActivity = false
	target.ZIndex = m.nextZIndex
	m.nextZIndex++
	m.focused = id
}

// FocusNextVisible focuses the window that was used last and is not minimized,
// excluding the given ID. If none exist, all windows are unfocused.
func (m *Manager) FocusNextVisible(excludeID string) {
	for _, w := range m.windows {
		w.Focused = false
	}
	m.focused = ""
	for _, w := range slices.Backward(m.byUse()) {
		if w.ID != excludeID {
			m.FocusWindow(w.ID)
			return
		}
	}
}

// byUse returns the visible windows, with the one that was used last at the end. The
// z-order is another one if a layout has changed it.
func (m *Manager) byUse() []*Window {
	windows := m.visibleWindows()
	slices.SortStableFunc(windows, func(a, b *Window) int { return cmp.Compare(a.ZIndex, b.ZIndex) })
	return windows
}

// FocusedWindow returns the currently focused window, or nil.
func (m *Manager) FocusedWindow() *Window {
	for _, w := range m.windows {
		if w.ID == m.focused {
			return w
		}
	}
	return nil
}

// WindowAt returns the topmost visible window at the given point, or nil.
// Iterates front-to-back (end of slice first).
func (m *Manager) WindowAt(p geometry.Point) *Window {
	for i := len(m.windows) - 1; i >= 0; i-- {
		w := m.windows[i]
		if w.Visible && !w.Minimized && w.Rect.Contains(p) {
			return w
		}
	}
	return nil
}

// Covered reports whether nothing of a window can be seen.
func (m *Manager) Covered(w *Window) bool {
	for y := w.Rect.Y; y < w.Rect.Bottom(); y++ {
		for x := w.Rect.X; x < w.Rect.Right(); x++ {
			if m.WindowAt(geometry.Point{X: x, Y: y}) == w {
				return false
			}
		}
	}
	return true
}

// Uncover changes the z-order if windows are covered from more than one side: the nearer
// a window is to the focused one, the higher it lies then. That leaves at least a corner
// to each tile.
func (m *Manager) Uncover() {
	focused := m.FocusedWindow()
	if focused == nil {
		return
	}
	var tiles []*Window
	hidden := false
	for _, w := range m.windows {
		if w.Visible && !w.Minimized && w.Resizable && w != focused {
			tiles = append(tiles, w)
			hidden = hidden || w.Rect.Intersect(focused.Rect) != w.Rect && m.Covered(w)
		}
	}
	if !hidden {
		return
	}
	distance := func(w *Window) int {
		dx := 2*(w.Rect.X-focused.Rect.X) + w.Rect.Width - focused.Rect.Width
		dy := 2*(w.Rect.Y-focused.Rect.Y) + w.Rect.Height - focused.Rect.Height
		return dx*dx + dy*dy
	}
	slices.SortStableFunc(tiles, func(a, b *Window) int { return cmp.Compare(distance(b), distance(a)) })
	reorder(m.windows, append(tiles, focused))
}

// Windows returns all windows in z-order (back to front) for rendering.
func (m *Manager) Windows() []*Window {
	return m.windows
}

// InOrder returns all windows in the order of the dock, in which they were opened.
func (m *Manager) InOrder() []*Window {
	windows := slices.Clone(m.windows)
	slices.SortFunc(windows, byOrder)
	return windows
}

func byOrder(a, b *Window) int {
	// An edited workspace file can give the same number to two windows.
	return cmp.Or(cmp.Compare(a.Order, b.Order), strings.Compare(a.ID, b.ID))
}

// PlaceNextTo moves a window in the order of the dock: directly before another one, or
// directly behind it.
func (m *Manager) PlaceNextTo(id, other string, behind bool) {
	windows := m.InOrder()
	from := slices.IndexFunc(windows, func(w *Window) bool { return w.ID == id })
	to := slices.IndexFunc(windows, func(w *Window) bool { return w.ID == other })
	if from < 0 || to < 0 || from == to {
		return
	}
	w := windows[from]
	if from < to {
		to--
	}
	if behind {
		to++
	}
	for i, w := range slices.Insert(slices.Delete(windows, from, from+1), to, w) {
		w.Order = i + 1
	}
}

// LastOrder returns the highest Order of all windows, 0 if there are none.
func (m *Manager) LastOrder() int {
	last := 0
	for _, w := range m.windows {
		last = max(last, w.Order)
	}
	return last
}

// WindowByID returns a window by its ID, or nil.
func (m *Manager) WindowByID(id string) *Window {
	for _, w := range m.windows {
		if w.ID == id {
			return w
		}
	}
	return nil
}

// Count returns the number of windows.
func (m *Manager) Count() int {
	return len(m.windows)
}

// VisibleCount returns the number of visible, non-minimized windows.
func (m *Manager) VisibleCount() int {
	count := 0
	for _, w := range m.windows {
		if w.Visible && !w.Minimized {
			count++
		}
	}
	return count
}

// CycleForward focuses the window that has not been used for the longest time, so
// repeating it leads to all of them.
func (m *Manager) CycleForward() {
	windows := m.byUse()
	if len(windows) < 2 {
		return
	}
	next := slices.IndexFunc(windows, func(w *Window) bool { return w.ID == m.focused }) + 1
	m.FocusWindow(windows[next%len(windows)].ID)
}

// CycleBackward focuses the window that was used before the focused one. That goes to the
// bottom of the z-order and counts as unused for the longest time, so repeating it leads
// to all windows.
func (m *Manager) CycleBackward() {
	focused := slices.IndexFunc(m.windows, func(w *Window) bool { return w.ID == m.focused })
	if focused < 0 || m.VisibleCount() < 2 {
		return
	}
	w := m.windows[focused]
	copy(m.windows[1:focused+1], m.windows[:focused])
	m.windows[0] = w
	for _, other := range m.windows {
		w.ZIndex = min(w.ZIndex, other.ZIndex-1)
	}
	m.FocusNextVisible("")
}

// Compact reports whether the screen is too small to lay windows out side by
// side (e.g. a phone over ssh). While it is, every resizable window is shown
// maximized. Measured on the full bounds, not the work area, so hiding the
// dock for a maximized window can't flip it back and forth.
func (m *Manager) Compact() bool {
	b := m.bounds
	if b.Width <= 0 || b.Height <= 0 {
		return false // size not known yet
	}
	return b.Width < 2*MinWindowWidth || b.Height < 2*MinWindowHeight
}

// ClampAllWindows re-lays out every window for the current work area:
// maximized windows fill it, snapped windows keep their half, and free
// windows are pulled back inside. Entering compact mode auto-maximizes
// every resizable window; leaving it restores the ones it maximized.
func (m *Manager) ClampAllWindows() {
	wa := m.WorkArea()
	compact := m.Compact()
	for _, w := range m.windows {
		switch {
		case compact && w.Resizable && !w.IsMaximized():
			Maximize(w, wa)
			w.AutoMaximized = true
		case !compact && w.AutoMaximized:
			Restore(w, wa)
		}
		Fit(w, wa)
	}
}

func (m *Manager) visibleWindows() []*Window {
	var result []*Window
	for _, w := range m.windows {
		if w.Visible && !w.Minimized {
			result = append(result, w)
		}
	}
	return result
}

// VisibleWindows returns visible, non-minimized windows in z-order (back to front).
func (m *Manager) VisibleWindows() []*Window {
	return m.visibleWindows()
}

// VisibleInOrder returns visible, non-minimized windows in the order of the dock,
// which doesn't change when z-order changes.
func (m *Manager) VisibleInOrder() []*Window {
	visible := m.visibleWindows()
	slices.SortFunc(visible, byOrder)
	return visible
}

// FocusedIndex returns the index of the focused window in the visible windows list,
// or -1 if no window is focused.
func (m *Manager) FocusedIndex() int {
	visible := m.visibleWindows()
	for i, w := range visible {
		if w.ID == m.focused {
			return i
		}
	}
	return -1
}
