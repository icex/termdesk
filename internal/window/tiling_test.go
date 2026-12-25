package window

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/icex/termdesk/pkg/geometry"
)

var testWorkArea = geometry.Rect{X: 0, Y: 1, Width: 120, Height: 38}

func TestSnapLeft(t *testing.T) {
	w := NewWindow("w1", "Test", geometry.Rect{X: 20, Y: 10, Width: 40, Height: 20}, nil)
	SnapLeft(w, testWorkArea)
	if w.Rect.X != 0 || w.Rect.Y != 1 || w.Rect.Width != 60 || w.Rect.Height != 38 {
		t.Errorf("SnapLeft: %v, want {0 1 60 38}", w.Rect)
	}
	if w.IsMaximized() {
		t.Error("snap should clear maximize state")
	}
}

func TestSnapRight(t *testing.T) {
	w := NewWindow("w1", "Test", geometry.Rect{X: 20, Y: 10, Width: 40, Height: 20}, nil)
	SnapRight(w, testWorkArea)
	if w.Rect.X != 60 || w.Rect.Y != 1 || w.Rect.Width != 60 || w.Rect.Height != 38 {
		t.Errorf("SnapRight: %v, want {60 1 60 38}", w.Rect)
	}
}

func TestMaximize(t *testing.T) {
	original := geometry.Rect{X: 20, Y: 10, Width: 40, Height: 20}
	w := NewWindow("w1", "Test", original, nil)

	Maximize(w, testWorkArea)
	if w.Rect != testWorkArea {
		t.Errorf("Maximize: %v, want %v", w.Rect, testWorkArea)
	}
	if !w.IsMaximized() {
		t.Error("expected maximized state")
	}
	if *w.PreMaxRect != original {
		t.Errorf("PreMaxRect = %v, want %v", *w.PreMaxRect, original)
	}
}

func TestMaximizeAlreadyMaximized(t *testing.T) {
	w := NewWindow("w1", "Test", geometry.Rect{X: 20, Y: 10, Width: 40, Height: 20}, nil)
	Maximize(w, testWorkArea)
	savedRect := *w.PreMaxRect

	// Calling again should be no-op
	Maximize(w, testWorkArea)
	if *w.PreMaxRect != savedRect {
		t.Error("double maximize should not change PreMaxRect")
	}
}

func TestRestore(t *testing.T) {
	original := geometry.Rect{X: 20, Y: 10, Width: 40, Height: 20}
	w := NewWindow("w1", "Test", original, nil)
	Maximize(w, testWorkArea)
	Restore(w, testWorkArea)

	if w.Rect != original {
		t.Errorf("Restore: %v, want %v", w.Rect, original)
	}
	if w.IsMaximized() {
		t.Error("should not be maximized after restore")
	}
}

func TestRestoreWhenNotMaximized(t *testing.T) {
	original := geometry.Rect{X: 20, Y: 10, Width: 40, Height: 20}
	w := NewWindow("w1", "Test", original, nil)
	Restore(w, testWorkArea) // should be no-op
	if w.Rect != original {
		t.Error("restore on non-maximized should not change rect")
	}
}

func TestToggleMaximize(t *testing.T) {
	original := geometry.Rect{X: 20, Y: 10, Width: 40, Height: 20}
	w := NewWindow("w1", "Test", original, nil)

	ToggleMaximize(w, testWorkArea)
	if w.Rect != testWorkArea {
		t.Error("first toggle should maximize")
	}

	ToggleMaximize(w, testWorkArea)
	if w.Rect != original {
		t.Error("second toggle should restore")
	}
}

func TestTileAllSingle(t *testing.T) {
	w := NewWindow("w1", "Test", geometry.Rect{X: 20, Y: 10, Width: 40, Height: 20}, nil)
	TileAll([]*Window{w}, testWorkArea)
	if w.Rect != testWorkArea {
		t.Errorf("single window tile: %v, want full work area %v", w.Rect, testWorkArea)
	}
}

func TestTileAllTwo(t *testing.T) {
	w1 := NewWindow("w1", "A", geometry.Rect{}, nil)
	w2 := NewWindow("w2", "B", geometry.Rect{}, nil)
	TileAll([]*Window{w1, w2}, testWorkArea)

	// Should split into 2 columns
	if w1.Rect.Width != 60 || w2.Rect.Width != 60 {
		t.Errorf("two tile widths: %d, %d, want 60, 60", w1.Rect.Width, w2.Rect.Width)
	}
	if w1.Rect.X != 0 || w2.Rect.X != 60 {
		t.Errorf("two tile positions: %d, %d", w1.Rect.X, w2.Rect.X)
	}
}

func TestTileAllFour(t *testing.T) {
	windows := make([]*Window, 4)
	for i := range windows {
		windows[i] = NewWindow("w", "W", geometry.Rect{}, nil)
	}
	TileAll(windows, testWorkArea)

	// Should be 2x2 grid
	if windows[0].Rect.X != 0 || windows[0].Rect.Y != 1 {
		t.Errorf("w0 position: %v", windows[0].Rect)
	}
	if windows[1].Rect.X != 60 {
		t.Errorf("w1.X = %d, want 60", windows[1].Rect.X)
	}
	if windows[2].Rect.Y != 20 {
		t.Errorf("w2.Y = %d, want 20", windows[2].Rect.Y)
	}
}

func TestTileAllSkipsMinimized(t *testing.T) {
	w1 := NewWindow("w1", "A", geometry.Rect{}, nil)
	w2 := NewWindow("w2", "B", geometry.Rect{}, nil)
	w2.Minimized = true
	w3 := NewWindow("w3", "C", geometry.Rect{}, nil)

	TileAll([]*Window{w1, w2, w3}, testWorkArea)
	// w2 is minimized, so only w1 and w3 should be tiled
	if w1.Rect.Width != 60 {
		t.Errorf("w1 width = %d, want 60 (half for 2 visible)", w1.Rect.Width)
	}
}

func TestTileAllEmpty(t *testing.T) {
	// Should not panic
	TileAll(nil, testWorkArea)
	TileAll([]*Window{}, testWorkArea)
}

func TestSnapTop(t *testing.T) {
	w := NewWindow("w1", "Test", geometry.Rect{X: 20, Y: 10, Width: 40, Height: 20}, nil)
	SnapTop(w, testWorkArea)
	want := geometry.Rect{X: 0, Y: 1, Width: 120, Height: 19}
	if w.Rect != want {
		t.Errorf("SnapTop: %v, want %v", w.Rect, want)
	}
	if w.IsMaximized() {
		t.Error("snap should clear maximize state")
	}
}

func TestSnapBottom(t *testing.T) {
	w := NewWindow("w1", "Test", geometry.Rect{X: 20, Y: 10, Width: 40, Height: 20}, nil)
	SnapBottom(w, testWorkArea)
	// halfH = 38/2 = 19, Y = 1+19 = 20, Height = 38-19 = 19
	want := geometry.Rect{X: 0, Y: 20, Width: 120, Height: 19}
	if w.Rect != want {
		t.Errorf("SnapBottom: %v, want %v", w.Rect, want)
	}
}

func TestCenterWindow(t *testing.T) {
	w := NewWindow("w1", "Test", geometry.Rect{X: 0, Y: 0, Width: 40, Height: 10}, nil)
	CenterWindow(w, testWorkArea)
	// 60% of 120 = 72, 70% of 38 = 26
	if w.Rect.Width != 72 || w.Rect.Height != 26 {
		t.Errorf("CenterWindow size: %dx%d, want 72x26", w.Rect.Width, w.Rect.Height)
	}
	// X = 0 + (120-72)/2 = 24, Y = 1 + (38-26)/2 = 7
	if w.Rect.X != 24 || w.Rect.Y != 7 {
		t.Errorf("CenterWindow pos: (%d,%d), want (24,7)", w.Rect.X, w.Rect.Y)
	}
}

func TestCenterWindowClearsMaximize(t *testing.T) {
	w := NewWindow("w1", "Test", geometry.Rect{X: 0, Y: 0, Width: 40, Height: 10}, nil)
	Maximize(w, testWorkArea)
	CenterWindow(w, testWorkArea)
	if w.IsMaximized() {
		t.Error("center should clear maximize state")
	}
}

func TestTileColumns(t *testing.T) {
	w1 := NewWindow("w1", "A", geometry.Rect{}, nil)
	w2 := NewWindow("w2", "B", geometry.Rect{}, nil)
	w3 := NewWindow("w3", "C", geometry.Rect{}, nil)
	TileColumns([]*Window{w1, w2, w3}, testWorkArea)

	if w1.Rect.X != 0 || w1.Rect.Width != 40 {
		t.Errorf("w1: X=%d Width=%d, want X=0 Width=40", w1.Rect.X, w1.Rect.Width)
	}
	if w2.Rect.X != 40 || w2.Rect.Width != 40 {
		t.Errorf("w2: X=%d Width=%d, want X=40 Width=40", w2.Rect.X, w2.Rect.Width)
	}
	// Last column gets remaining: 120 - 80 = 40
	if w3.Rect.X != 80 || w3.Rect.Width != 40 {
		t.Errorf("w3: X=%d Width=%d, want X=80 Width=40", w3.Rect.X, w3.Rect.Width)
	}
	// All full height
	for _, w := range []*Window{w1, w2, w3} {
		if w.Rect.Height != 38 || w.Rect.Y != 1 {
			t.Errorf("column: Y=%d Height=%d, want Y=1 Height=38", w.Rect.Y, w.Rect.Height)
		}
	}
}

func TestTileColumnsEmpty(t *testing.T) {
	TileColumns(nil, testWorkArea)
	TileColumns([]*Window{}, testWorkArea)
}

func TestTileRows(t *testing.T) {
	w1 := NewWindow("w1", "A", geometry.Rect{}, nil)
	w2 := NewWindow("w2", "B", geometry.Rect{}, nil)
	TileRows([]*Window{w1, w2}, testWorkArea)

	// 38/2 = 19
	if w1.Rect.Y != 1 || w1.Rect.Height != 19 {
		t.Errorf("w1: Y=%d Height=%d, want Y=1 Height=19", w1.Rect.Y, w1.Rect.Height)
	}
	if w2.Rect.Y != 20 || w2.Rect.Height != 19 {
		t.Errorf("w2: Y=%d Height=%d, want Y=20 Height=19", w2.Rect.Y, w2.Rect.Height)
	}
	// All full width
	if w1.Rect.Width != 120 || w2.Rect.Width != 120 {
		t.Errorf("widths: %d, %d, want 120", w1.Rect.Width, w2.Rect.Width)
	}
}

func TestTileRowsEmpty(t *testing.T) {
	TileRows(nil, testWorkArea)
	TileRows([]*Window{}, testWorkArea)
}

func TestCascade(t *testing.T) {
	windows := make([]*Window, 3)
	for i := range windows {
		windows[i] = NewWindow("w", "W", geometry.Rect{}, nil)
	}
	Cascade(windows, testWorkArea)

	// 60% of 120 = 72, 70% of 38 = 26
	for i, w := range windows {
		if w.Rect.Width != 72 || w.Rect.Height != 26 {
			t.Errorf("w%d size: %dx%d, want 72x26", i, w.Rect.Width, w.Rect.Height)
		}
	}
	// Windows should be offset diagonally
	if windows[0].Rect.X >= windows[1].Rect.X {
		t.Error("w0 should be left of w1")
	}
	if windows[0].Rect.Y >= windows[1].Rect.Y {
		t.Error("w0 should be above w1")
	}
}

func TestCascadeEmpty(t *testing.T) {
	Cascade(nil, testWorkArea)
	Cascade([]*Window{}, testWorkArea)
}

func TestCascadeSkipsMinimized(t *testing.T) {
	w1 := NewWindow("w1", "A", geometry.Rect{}, nil)
	w2 := NewWindow("w2", "B", geometry.Rect{}, nil)
	w2.Minimized = true
	Cascade([]*Window{w1, w2}, testWorkArea)
	// w2 minimized → only w1 cascaded
	if w1.Rect.Width != 72 {
		t.Errorf("w1 width = %d, want 72", w1.Rect.Width)
	}
}

func TestMoveWindow(t *testing.T) {
	w := NewWindow("w1", "Test", geometry.Rect{X: 20, Y: 10, Width: 40, Height: 20}, nil)
	MoveWindow(w, 4, 0, testWorkArea)
	if w.Rect.X != 24 {
		t.Errorf("MoveWindow right: X=%d, want 24", w.Rect.X)
	}
	if w.Rect.Y != 10 {
		t.Errorf("MoveWindow right: Y=%d, want 10", w.Rect.Y)
	}
}

func TestMoveWindowClamped(t *testing.T) {
	w := NewWindow("w1", "Test", geometry.Rect{X: 78, Y: 1, Width: 40, Height: 20}, nil)
	MoveWindow(w, 4, 0, testWorkArea)
	if w.Rect.Right() > testWorkArea.Right() {
		t.Errorf("move should clamp: Right()=%d > work area right=%d", w.Rect.Right(), testWorkArea.Right())
	}
}

func TestMoveWindowUp(t *testing.T) {
	w := NewWindow("w1", "Test", geometry.Rect{X: 20, Y: 10, Width: 40, Height: 20}, nil)
	MoveWindow(w, 0, -4, testWorkArea)
	if w.Rect.Y != 6 {
		t.Errorf("MoveWindow up: Y=%d, want 6", w.Rect.Y)
	}
}

func TestMoveWindowClearsMaximize(t *testing.T) {
	w := NewWindow("w1", "Test", geometry.Rect{X: 0, Y: 0, Width: 40, Height: 20}, nil)
	Maximize(w, testWorkArea)
	MoveWindow(w, 4, 0, testWorkArea)
	if w.IsMaximized() {
		t.Error("move should clear maximize state")
	}
}

func TestResizeWindow(t *testing.T) {
	w := NewWindow("w1", "Test", geometry.Rect{X: 20, Y: 10, Width: 50, Height: 20}, nil)
	ResizeWindow(w, 4, 0, testWorkArea)
	if w.Rect.Width != 54 {
		t.Errorf("ResizeWindow grow: Width=%d, want 54", w.Rect.Width)
	}
}

func TestResizeWindowShrink(t *testing.T) {
	w := NewWindow("w1", "Test", geometry.Rect{X: 20, Y: 10, Width: 50, Height: 20}, nil)
	ResizeWindow(w, -4, -2, testWorkArea)
	if w.Rect.Width != 46 {
		t.Errorf("ResizeWindow shrink: Width=%d, want 46", w.Rect.Width)
	}
	if w.Rect.Height != 18 {
		t.Errorf("ResizeWindow shrink: Height=%d, want 18", w.Rect.Height)
	}
}

func TestResizeWindowMinimum(t *testing.T) {
	w := NewWindow("w1", "Test", geometry.Rect{X: 20, Y: 10, Width: 42, Height: 12}, nil)
	ResizeWindow(w, -20, -20, testWorkArea)
	if w.Rect.Width < MinWindowWidth {
		t.Errorf("width %d below minimum %d", w.Rect.Width, MinWindowWidth)
	}
	if w.Rect.Height < MinWindowHeight {
		t.Errorf("height %d below minimum %d", w.Rect.Height, MinWindowHeight)
	}
}

func TestMaximizeAll(t *testing.T) {
	w1 := NewWindow("w1", "A", geometry.Rect{X: 5, Y: 5, Width: 40, Height: 20}, nil)
	w2 := NewWindow("w2", "B", geometry.Rect{X: 10, Y: 10, Width: 30, Height: 15}, nil)
	w3 := NewWindow("w3", "C", geometry.Rect{X: 0, Y: 0, Width: 20, Height: 10}, nil)
	w3.Minimized = true // minimized windows should be skipped
	MaximizeAll([]*Window{w1, w2, w3}, testWorkArea)
	if w1.Rect != testWorkArea {
		t.Errorf("w1 not maximized: %v", w1.Rect)
	}
	if w2.Rect != testWorkArea {
		t.Errorf("w2 not maximized: %v", w2.Rect)
	}
	if w3.Rect.Width == testWorkArea.Width {
		t.Error("minimized window should not be maximized")
	}
	if w1.PreMaxRect == nil {
		t.Error("w1 should have PreMaxRect saved")
	}
	if w2.PreMaxRect == nil {
		t.Error("w2 should have PreMaxRect saved")
	}
}

func TestMaximizeAllPreservesExistingMaxState(t *testing.T) {
	w := NewWindow("w1", "A", geometry.Rect{X: 5, Y: 5, Width: 40, Height: 20}, nil)
	// Maximize first
	Maximize(w, testWorkArea)
	origPre := *w.PreMaxRect
	// MaximizeAll should not overwrite existing PreMaxRect
	MaximizeAll([]*Window{w}, testWorkArea)
	if *w.PreMaxRect != origPre {
		t.Errorf("PreMaxRect should be preserved, got %v want %v", *w.PreMaxRect, origPre)
	}
}

func TestMaximizeAllSkipsNonResizable(t *testing.T) {
	w1 := NewWindow("w1", "A", geometry.Rect{X: 5, Y: 5, Width: 40, Height: 20}, nil)
	w2 := NewWindow("w2", "B", geometry.Rect{X: 10, Y: 10, Width: 30, Height: 15}, nil)
	w2.Resizable = false // fixed-size window
	origW2 := w2.Rect

	MaximizeAll([]*Window{w1, w2}, testWorkArea)

	if w1.Rect != testWorkArea {
		t.Errorf("resizable w1 should be maximized: %v", w1.Rect)
	}
	if w2.Rect != origW2 {
		t.Errorf("non-resizable w2 should be unchanged: got %v, want %v", w2.Rect, origW2)
	}
	if w2.PreMaxRect != nil {
		t.Error("non-resizable w2 should not have PreMaxRect set")
	}
}

func TestTileAllSkipsNonResizable(t *testing.T) {
	w1 := NewWindow("w1", "A", geometry.Rect{X: 5, Y: 5, Width: 40, Height: 20}, nil)
	w2 := NewWindow("w2", "B", geometry.Rect{X: 10, Y: 10, Width: 30, Height: 15}, nil)
	w2.Resizable = false
	origW2 := w2.Rect

	TileAll([]*Window{w1, w2}, testWorkArea)

	// w1 should fill the entire work area (only resizable window)
	if w1.Rect != testWorkArea {
		t.Errorf("resizable w1 should fill work area: %v", w1.Rect)
	}
	if w2.Rect != origW2 {
		t.Errorf("non-resizable w2 should be unchanged: got %v, want %v", w2.Rect, origW2)
	}
}

func TestTileColumnsSkipsNonResizable(t *testing.T) {
	w1 := NewWindow("w1", "A", geometry.Rect{}, nil)
	w2 := NewWindow("w2", "B", geometry.Rect{X: 10, Y: 10, Width: 30, Height: 15}, nil)
	w2.Resizable = false
	origW2 := w2.Rect

	TileColumns([]*Window{w1, w2}, testWorkArea)

	if w1.Rect.Width != testWorkArea.Width {
		t.Errorf("w1 should get full width: %d", w1.Rect.Width)
	}
	if w2.Rect != origW2 {
		t.Errorf("non-resizable w2 should be unchanged: got %v, want %v", w2.Rect, origW2)
	}
}

func TestTileRowsSkipsNonResizable(t *testing.T) {
	w1 := NewWindow("w1", "A", geometry.Rect{}, nil)
	w2 := NewWindow("w2", "B", geometry.Rect{X: 10, Y: 10, Width: 30, Height: 15}, nil)
	w2.Resizable = false
	origW2 := w2.Rect

	TileRows([]*Window{w1, w2}, testWorkArea)

	if w1.Rect.Height != testWorkArea.Height {
		t.Errorf("w1 should get full height: %d", w1.Rect.Height)
	}
	if w2.Rect != origW2 {
		t.Errorf("non-resizable w2 should be unchanged: got %v, want %v", w2.Rect, origW2)
	}
}

func TestCascadeSkipsNonResizable(t *testing.T) {
	w1 := NewWindow("w1", "A", geometry.Rect{}, nil)
	w2 := NewWindow("w2", "B", geometry.Rect{X: 10, Y: 10, Width: 30, Height: 15}, nil)
	w2.Resizable = false
	origW2 := w2.Rect

	Cascade([]*Window{w1, w2}, testWorkArea)

	if w1.Rect.Width != 72 {
		t.Errorf("w1 should be cascaded: width=%d, want 72", w1.Rect.Width)
	}
	if w2.Rect != origW2 {
		t.Errorf("non-resizable w2 should be unchanged: got %v, want %v", w2.Rect, origW2)
	}
}

func TestResizeWindowMaxBoundsClamping(t *testing.T) {
	// Work area is 120x38 starting at Y=1
	w := NewWindow("w1", "Test", geometry.Rect{X: 0, Y: 1, Width: 100, Height: 30}, nil)
	// Try to grow beyond work area width
	ResizeWindow(w, 50, 0, testWorkArea)
	if w.Rect.Width > testWorkArea.Width {
		t.Errorf("width %d exceeds work area width %d", w.Rect.Width, testWorkArea.Width)
	}
	if w.Rect.Width != testWorkArea.Width {
		t.Errorf("width should be clamped to work area: got %d, want %d", w.Rect.Width, testWorkArea.Width)
	}
}

func TestResizeWindowMaxHeightClamping(t *testing.T) {
	w := NewWindow("w1", "Test", geometry.Rect{X: 0, Y: 1, Width: 50, Height: 30}, nil)
	// Try to grow beyond work area height
	ResizeWindow(w, 0, 50, testWorkArea)
	if w.Rect.Height > testWorkArea.Height {
		t.Errorf("height %d exceeds work area height %d", w.Rect.Height, testWorkArea.Height)
	}
	if w.Rect.Height != testWorkArea.Height {
		t.Errorf("height should be clamped to work area: got %d, want %d", w.Rect.Height, testWorkArea.Height)
	}
}

func TestCenterWindowTinyWorkArea(t *testing.T) {
	// Work area smaller than MinWindowWidth x MinWindowHeight
	tinyWA := geometry.Rect{X: 0, Y: 0, Width: 30, Height: 8}
	w := NewWindow("w1", "Test", geometry.Rect{X: 0, Y: 0, Width: 40, Height: 10}, nil)
	CenterWindow(w, tinyWA)

	// 60% of 30 = 18, which is < MinWindowWidth(40), so cw = 40
	// But 40 > 30 (work area width), so cw gets clamped to 30
	if w.Rect.Width > tinyWA.Width {
		t.Errorf("width %d exceeds tiny work area width %d", w.Rect.Width, tinyWA.Width)
	}
	if w.Rect.Width != tinyWA.Width {
		t.Errorf("width should be clamped to work area: got %d, want %d", w.Rect.Width, tinyWA.Width)
	}

	// 70% of 8 = 5, which is < MinWindowHeight(10), so ch = 10
	// But 10 > 8 (work area height), so ch gets clamped to 8
	if w.Rect.Height > tinyWA.Height {
		t.Errorf("height %d exceeds tiny work area height %d", w.Rect.Height, tinyWA.Height)
	}
	if w.Rect.Height != tinyWA.Height {
		t.Errorf("height should be clamped to work area: got %d, want %d", w.Rect.Height, tinyWA.Height)
	}
}

func TestCascadeTinyWorkArea(t *testing.T) {
	// Work area where 60% width < MinWindowWidth and 70% height < MinWindowHeight
	tinyWA := geometry.Rect{X: 0, Y: 0, Width: 50, Height: 12}
	w1 := NewWindow("w1", "A", geometry.Rect{}, nil)
	w2 := NewWindow("w2", "B", geometry.Rect{}, nil)
	Cascade([]*Window{w1, w2}, tinyWA)

	// 60% of 50 = 30, < MinWindowWidth(40), so cw = 40
	// 70% of 12 = 8, < MinWindowHeight(10), so ch = 10
	if w1.Rect.Width != 40 {
		t.Errorf("cascade tiny width = %d, want MinWindowWidth(%d)", w1.Rect.Width, MinWindowWidth)
	}
	if w1.Rect.Height != 10 {
		t.Errorf("cascade tiny height = %d, want MinWindowHeight(%d)", w1.Rect.Height, MinWindowHeight)
	}

	// maxX = 0 + 50 - 40 = 10, maxY = 0 + 12 - 10 = 2
	// w1: x = 0 + (0*3)%(10+1) = 0, y = 0 + (0*2)%(2+1) = 0
	// w2: x = 0 + (1*3)%(10+1) = 3, y = 0 + (1*2)%(2+1) = 2
	if w2.Rect.X != 3 || w2.Rect.Y != 2 {
		t.Errorf("cascade tiny w2 position: (%d, %d), want (3, 2)", w2.Rect.X, w2.Rect.Y)
	}
}

func TestCascadeVeryTinyWorkArea(t *testing.T) {
	// Work area exactly equal to MinWindowWidth/MinWindowHeight:
	// maxX = workArea.X + workArea.Width - cw = 0 + 40 - 40 = 0
	// maxY = workArea.Y + workArea.Height - ch = 0 + 10 - 10 = 0
	// This triggers the maxX <= workArea.X and maxY <= workArea.Y branches
	veryTinyWA := geometry.Rect{X: 0, Y: 0, Width: 40, Height: 10}
	w1 := NewWindow("w1", "A", geometry.Rect{}, nil)
	w2 := NewWindow("w2", "B", geometry.Rect{}, nil)
	Cascade([]*Window{w1, w2}, veryTinyWA)

	// All windows should be placed at workArea origin
	if w1.Rect.X != 0 || w1.Rect.Y != 0 {
		t.Errorf("very tiny cascade w1: (%d, %d), want (0, 0)", w1.Rect.X, w1.Rect.Y)
	}
	if w2.Rect.X != 0 || w2.Rect.Y != 0 {
		t.Errorf("very tiny cascade w2: (%d, %d), want (0, 0)", w2.Rect.X, w2.Rect.Y)
	}
}

func TestRestoreReturnsToSnap(t *testing.T) {
	w := NewWindow("w1", "Test", geometry.Rect{X: 5, Y: 5, Width: 40, Height: 20}, nil)
	SnapLeft(w, testWorkArea)
	Maximize(w, testWorkArea)

	bigger := geometry.Rect{X: 0, Y: 1, Width: testWorkArea.Width * 2, Height: testWorkArea.Height}
	Restore(w, bigger)
	if want := SnapRect(w, SnapLeftHalf, bigger); w.Rect != want {
		t.Errorf("Restore = %v, want snapped %v", w.Rect, want)
	}
}

func TestToggleMaximizePromotesAutoMaximized(t *testing.T) {
	w := NewWindow("w1", "Test", geometry.Rect{X: 5, Y: 5, Width: 40, Height: 20}, nil)
	Maximize(w, testWorkArea)
	w.AutoMaximized = true

	ToggleMaximize(w, testWorkArea)
	if !w.IsMaximized() || w.AutoMaximized {
		t.Errorf("want explicit maximize, got max=%v auto=%v", w.IsMaximized(), w.AutoMaximized)
	}
}

func TestMoveClearsSnap(t *testing.T) {
	w := NewWindow("w1", "Test", geometry.Rect{X: 5, Y: 5, Width: 40, Height: 20}, nil)
	SnapRight(w, testWorkArea)
	MoveWindow(w, -MoveStep, 0, testWorkArea)
	if w.Snap != SnapNone {
		t.Errorf("Snap = %v after move, want none", w.Snap)
	}
}

// share is part i of n when total cells are divided without a minimum size.
func share(i, n, total int) (start, size int) {
	size = total / n
	if i == n-1 {
		return i * size, total - i*size
	}
	return i * size, size
}

// tileLayout puts windows into a grid, in the order of their IDs.
type tileLayout struct {
	name        string
	least, most int // number of windows
	place       func([]*Window, geometry.Rect)
	grid        func(n int) (cols, rows int)
}

func tileLayouts() []tileLayout {
	columns := func(n int) (int, int) { return n, 1 }
	rows := func(n int) (int, int) { return 1, n }
	square := func(n int) (cols, rows int) {
		for cols, rows = 1, 1; cols*rows < n; {
			if cols <= rows {
				cols++
			} else {
				rows++
			}
		}
		return cols, rows
	}
	return []tileLayout{
		{"columns", 1, 40, TileColumns, columns},
		{"rows", 1, 40, TileRows, rows},
		{"all", 1, 40, TileAll, square},
		{"left and right", 2, 2, func(w []*Window, area geometry.Rect) {
			SnapLeft(w[0], area)
			SnapRight(w[1], area)
		}, columns},
		{"top and bottom", 2, 2, func(w []*Window, area geometry.Rect) {
			SnapTop(w[0], area)
			SnapBottom(w[1], area)
		}, rows},
		{"halves of a screen that shrinks", 2, 2, func(w []*Window, area geometry.Rect) {
			SnapTop(w[0], testWorkArea)
			SnapBottom(w[1], testWorkArea)
			Fit(w[0], area)
			Fit(w[1], area)
		}, rows},
	}
}

// Tiles and halves always have room for the buttons, the start of the title and
// some content. They overlap evenly where they do not fit side by side.
func TestTilesCanBeUsed(t *testing.T) {
	const minWidth = 20
	check := func(l tileLayout, area geometry.Rect, n, titleRows int) error {
		windows := make([]*Window, n)
		for i := range windows {
			windows[i] = NewWindow(fmt.Sprintf("%02d", i), "", geometry.Rect{}, nil)
			windows[i].TitleBarHeight = titleRows
		}
		l.place(slices.Clone(windows), area)
		cols, rows := l.grid(n)
		minHeight := titleRows + 2 // one row of content and the border
		for i, w := range windows {
			col, row := i%cols, i/cols
			r := w.Rect
			if r.Width < min(minWidth, area.Width) || r.Height < min(minHeight, area.Height) {
				return fmt.Errorf("%d at %v is too small", i, r)
			}
			if r.Intersect(area) != r {
				return fmt.Errorf("%d at %v is not in the work area", i, r)
			}
			x, width := share(col, cols, area.Width)
			if area.Width/cols >= minWidth && (r.X != area.X+x || r.Width != width) {
				return fmt.Errorf("%d at %v should have width %d at %d", i, r, width, area.X+x)
			}
			y, height := share(row, rows, area.Height)
			if area.Height/rows >= minHeight && (r.Y != area.Y+y || r.Height != height) {
				return fmt.Errorf("%d at %v should have height %d at %d", i, r, height, area.Y+y)
			}
			// The first tiles start and the last ones end where the work area does,
			// with the same distances and no gap in between.
			if col == 0 && r.X != area.X || col == cols-1 && r.Right() != area.Right() ||
				row == 0 && r.Y != area.Y || row == rows-1 && r.Bottom() != area.Bottom() {
				return fmt.Errorf("%d at %v does not reach the edge", i, r)
			}
			if col > 0 {
				first, before := windows[1].Rect.X-area.X, windows[i-1].Rect
				if step := r.X - before.X; r.X > before.Right() || step < first || step > first+1 {
					return fmt.Errorf("%d at %v is too far from %v", i, r, before)
				}
			}
			if row > 0 {
				first, before := windows[cols].Rect.Y-area.Y, windows[i-cols].Rect
				if step := r.Y - before.Y; r.Y > before.Bottom() || step < first || step > first+1 {
					return fmt.Errorf("%d at %v is too far from %v", i, r, before)
				}
			}
		}
		return nil
	}
	for _, l := range tileLayouts() {
		t.Run(l.name, func(t *testing.T) {
			for _, titleRows := range []int{1, 3} {
				for _, width := range []int{20, 21, 33, 39, 45, 79, 80, 100, 120, 200} {
					for _, height := range []int{3, 4, 5, 8, 10, 22, 28, 38, 60} {
						for n := l.least; n <= l.most; n++ {
							area := geometry.Rect{Y: 1, Width: width, Height: height}
							if err := check(l, area, n, titleRows); err != nil {
								t.Fatalf("%d windows with %d title rows on %dx%d: %v", n, titleRows, width, height, err)
							}
						}
					}
				}
			}
		})
	}
}

// cellsOf returns how many cells of each window are not covered by another one.
func cellsOf(m *Manager) map[*Window]int {
	cells := make(map[*Window]int)
	area := m.WorkArea()
	for y := area.Y; y < area.Bottom(); y++ {
		for x := area.X; x < area.Right(); x++ {
			cells[m.WindowAt(geometry.Point{X: x, Y: y})]++
		}
	}
	return cells
}

// Tiles that overlap leave something of each other free, and nothing covers the
// focused one. Where there is room for all, the order stays as it is.
func TestOverlappingTilesCanBeSeen(t *testing.T) {
	check := func(l tileLayout, m *Manager) error {
		order := slices.Clone(m.Windows())
		l.place(m.Windows(), m.WorkArea())
		cells, overlap := cellsOf(m), false
		for i, w := range order {
			inSamePlace := func(other *Window) bool { return other.Rect == w.Rect && cells[other] > 0 }
			if !slices.ContainsFunc(order, inSamePlace) {
				return fmt.Errorf("%s at %v cannot be seen", w.ID, w.Rect)
			}
			if w.Focused && cells[w] != w.Rect.Width*w.Rect.Height {
				return fmt.Errorf("%s at %v has the focus and is covered", w.ID, w.Rect)
			}
			overlap = overlap || slices.ContainsFunc(order[:i], func(other *Window) bool { return other.Rect.Overlaps(w.Rect) })
		}
		if !overlap && !slices.Equal(m.Windows(), order) {
			return fmt.Errorf("the order changed without need")
		}
		return nil
	}
	random := rand.New(rand.NewPCG(1, 2))
	for _, l := range tileLayouts()[:3] {
		t.Run(l.name, func(t *testing.T) {
			for _, size := range [][2]int{{20, 5}, {40, 12}, {45, 30}, {80, 10}, {80, 24}, {100, 30}, {200, 60}} {
				for n := 1; n <= 30; n++ {
					for focused := range n {
						m := NewManager(size[0], size[1])
						m.SetReserved(1, 1)
						for _, id := range random.Perm(n) {
							w := NewWindow(fmt.Sprintf("%02d", id), "", geometry.Rect{}, nil)
							w.Order = id + 1
							m.AddWindow(w)
						}
						m.FocusWindow(fmt.Sprintf("%02d", focused))
						if err := check(l, m); err != nil {
							t.Fatalf("%d windows on %dx%d, focus on %d: %v", n, size[0], size[1], focused, err)
						}
					}
				}
			}
		})
	}
}

// In two columns no tile can disappear between others, so only the focused one covers
// the start of a title.
func TestTitlesOfTwoColumnsCanBeRead(t *testing.T) {
	for focused := range 4 {
		m := NewManager(34, 24)
		m.SetReserved(1, 1)
		for id := range 4 {
			m.AddWindow(NewWindow(fmt.Sprint(id), "", geometry.Rect{}, nil))
		}
		m.FocusWindow(fmt.Sprint(focused))
		TileAll(m.Windows(), m.WorkArea())
		for _, w := range m.Windows() {
			if on := m.WindowAt(geometry.Point{X: w.Rect.X + 1, Y: w.Rect.Y}); on != w && !on.Focused {
				t.Errorf("focus on %d: %s covers the title of %s", focused, on.ID, w.ID)
			}
		}
	}
}

// Whatever tile gets the focus, Uncover leaves something of each other one free.
func TestUncoverTiles(t *testing.T) {
	for _, l := range tileLayouts()[:3] {
		for _, size := range [][2]int{{20, 5}, {40, 12}, {40, 24}, {45, 20}, {80, 10}, {80, 24}} {
			for n := 1; n <= 12; n++ {
				for before := range n {
					for focused := range n {
						m := NewManager(size[0], size[1])
						m.SetReserved(1, 1)
						for i := range n {
							m.AddWindow(NewWindow(fmt.Sprint(i), "", geometry.Rect{}, nil))
						}
						fixed := NewWindow("fixed", "", geometry.Rect{X: 3, Y: 2, Width: 4, Height: 2}, nil)
						fixed.Resizable = false
						m.AddWindow(fixed)
						m.FocusWindow(fmt.Sprint(before))
						l.place(m.Windows(), m.WorkArea())
						m.FocusWindow(fmt.Sprint(focused))
						lowest := slices.Index(m.Windows(), fixed)

						m.Uncover()
						cells := cellsOf(m)
						for _, w := range m.Windows() {
							inSamePlace := func(other *Window) bool { return other.Rect == w.Rect && cells[other] > 0 }
							if w != fixed && !slices.ContainsFunc(m.Windows(), inSamePlace) {
								t.Fatalf("%s on %dx%d, focus from %d to %d of %d: %s at %v cannot be seen", l.name, size[0], size[1], before, focused, n, w.ID, w.Rect)
							}
							if w.Focused && cells[w] != w.Rect.Width*w.Rect.Height {
								t.Fatalf("%s on %dx%d, focus from %d to %d of %d: the focused tile is covered", l.name, size[0], size[1], before, focused, n)
							}
						}
						if i := slices.Index(m.Windows(), fixed); i != lowest {
							t.Fatalf("the window of a fixed size went from %d to %d in the z-order", lowest, i)
						}
					}
				}
			}
		}
	}
}

func TestUncoverLeavesTheOrderWithoutNeed(t *testing.T) {
	m := newTestManager()
	m.AddWindow(newTestWindow("a", "", 60, 5, 40, 10))
	m.AddWindow(newTestWindow("b", "", 0, 0, 40, 10))
	m.AddWindow(newTestWindow("below", "", 12, 3, 10, 5)) // only the focused one covers it
	m.AddWindow(newTestWindow("c", "", 10, 2, 40, 10))
	m.FocusWindow("c")
	m.Uncover()
	var order []string
	for _, w := range m.Windows() {
		order = append(order, w.ID)
	}
	if !slices.Equal(order, []string{"a", "b", "below", "c"}) {
		t.Errorf("the z-order is %v now", order)
	}
}

// Rows that overlap cover the end of the one before, not its title bar. Only the
// focused one covers the title bar of the next.
func TestOverlappingRowsShowTheirTitleBars(t *testing.T) {
	m := NewManager(80, 24)
	m.SetReserved(1, 1)
	for i := range 10 {
		w := NewWindow(fmt.Sprint(9-i), "", geometry.Rect{}, nil)
		w.Order = 10 - i // not the z-order
		m.AddWindow(w)
	}
	m.FocusWindow("4")
	TileRows(m.Windows(), m.WorkArea())
	for _, w := range m.Windows() {
		if w.ContentRect().IsEmpty() {
			t.Errorf("%s at %v has only a title bar", w.ID, w.Rect)
		}
		at := geometry.Point{X: 40, Y: w.Rect.Y}
		if m.WindowAt(at) != w && w.ID != "5" {
			t.Errorf("the title bar of %s is covered by %s", w.ID, m.WindowAt(at).ID)
		}
	}
}

// A window of a fixed size is no tile, but it must not cover a focused one either.
func TestOverlappingTilesBelowAFixedSizeWindow(t *testing.T) {
	for _, l := range tileLayouts()[:3] {
		for _, focused := range []string{"0", "4", "8", "fixed"} {
			m := NewManager(50, 10)
			m.SetReserved(1, 1)
			for i := range 9 {
				m.AddWindow(NewWindow(fmt.Sprint(i), "", geometry.Rect{}, nil))
			}
			place := geometry.Rect{X: 5, Y: 2, Width: 40, Height: 6}
			fixed := NewWindow("fixed", "", place, nil)
			fixed.Resizable = false
			m.AddWindow(fixed)
			m.FocusWindow(focused)

			l.place(m.Windows(), m.WorkArea())
			if w := m.FocusedWindow(); cellsOf(m)[w] != w.Rect.Width*w.Rect.Height || w.Rect.Height < 3 {
				t.Errorf("%s: %s at %v has the focus and is covered or too small", l.name, focused, w.Rect)
			}
			if fixed.Rect != place {
				t.Errorf("%s: the fixed window moved to %v", l.name, fixed.Rect)
			}
		}
	}
}

// The title bars can have different heights after a change of the theme.
func TestTilesLeaveRoomBelowTheTallestTitleBar(t *testing.T) {
	var windows []*Window
	for i, titleRows := range []int{1, 4, 2} {
		w := NewWindow(fmt.Sprint(i), "", geometry.Rect{}, nil)
		w.TitleBarHeight = titleRows
		windows = append(windows, w)
	}
	TileRows(slices.Clone(windows), geometry.Rect{Width: 80, Height: 12})
	for i, w := range windows {
		if want := (geometry.Rect{Y: 3 * i, Width: 80, Height: 6}); w.Rect != want {
			t.Errorf("window %d = %v, want %v", i, w.Rect, want)
		}
	}
}

// Older versions left windows without any height, also as the size before Maximize.
func TestRestoreGivesSpace(t *testing.T) {
	area := geometry.Rect{Y: 1, Width: 80, Height: 22}
	w := NewWindow("w", "", geometry.Rect{X: 5, Y: 3, Width: 60}, nil)
	Maximize(w, area)
	Restore(w, area)
	if w.ContentRect().IsEmpty() {
		t.Errorf("no space for the program at %v", w.Rect)
	}
}

// A window of a fixed size cannot be made bigger again by the user.
func TestFixedSizeAfterSmallScreen(t *testing.T) {
	m := NewManager(120, 40)
	m.SetReserved(1, 1)
	w := NewWindow("calc", "", geometry.Rect{X: 50, Y: 10, Width: 60, Height: 24}, nil)
	w.Resizable = false
	m.AddWindow(w)
	for _, screen := range []struct{ width, height, w, h int }{{50, 30, 50, 24}, {100, 15, 60, 13}, {40, 10, 40, 8}, {120, 40, 60, 24}} {
		m.SetBounds(screen.width, screen.height)
		m.ClampAllWindows()
		if r := w.Rect; r.Width != screen.w || r.Height != screen.h || r.Intersect(m.WorkArea()) != r {
			t.Errorf("on a screen of %dx%d the window is at %v, want a size of %dx%d", screen.width, screen.height, r, screen.w, screen.h)
		}
	}
}
