package app

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/icex/termdesk/internal/menubar"
	"github.com/icex/termdesk/internal/settings"
	"github.com/icex/termdesk/internal/window"
	"github.com/icex/termdesk/pkg/geometry"
)

// animationFrames shows up to n frames, fewer if nothing is animated any more.
func animationFrames(m Model, n int) Model {
	now := time.Now()
	for i := 0; i < n && m.hasActiveAnimations(); i++ {
		now = now.Add(animFrameRate)
		ret, _ := m.Update(AnimationTickMsg{Time: now})
		m = ret.(Model)
	}
	return m
}

func dragWindowBy(m Model, x, y, dx, dy int) Model {
	for _, msg := range []tea.Msg{
		tea.MouseClickMsg(tea.Mouse{X: x, Y: y, Button: tea.MouseLeft}),
		tea.MouseMotionMsg(tea.Mouse{X: x + dx, Y: y + dy, Button: tea.MouseLeft}),
		tea.MouseReleaseMsg(tea.Mouse{X: x + dx, Y: y + dy, Button: tea.MouseLeft}),
	} {
		ret, _ := m.Update(msg)
		m = ret.(Model)
	}
	return m
}

type windowStep struct {
	name string
	do   func(Model) Model
}

// windowSteps are the ways to give the focused window another place.
func windowSteps(tiling bool) []windowStep {
	onFocused := func(do func(Model, *window.Window) Model) func(Model) Model {
		return func(m Model) Model {
			if w := m.wm.FocusedWindow(); w != nil {
				return do(m, w)
			}
			return m
		}
	}
	steps := []windowStep{
		{"open", func(m Model) Model {
			id := fmt.Sprintf("new%d", m.wm.Count())
			w := window.NewWindow(id, id, geometry.Rect{X: 30, Y: 9, Width: 60, Height: 20}, nil)
			m.wm.AddWindow(w)
			m.startWindowAnimation(id, AnimOpen, geometry.Rect{X: 60, Y: 19, Width: 1, Height: 1}, w.Rect)
			if m.tilingMode {
				m.applyTilingLayout()
			}
			return m
		}},
		{"drag", onFocused(func(m Model, w *window.Window) Model {
			return dragWindowBy(m, w.Rect.X+8, w.Rect.Y, 7, 3)
		})},
		{"drag corner", onFocused(func(m Model, w *window.Window) Model {
			return dragWindowBy(m, w.Rect.Right()-1, w.Rect.Bottom()-1, -6, -3)
		})},
		{"restore from dock", func(m Model) Model {
			for _, w := range m.wm.Windows() {
				if w.Minimized {
					m.restoreMinimizedWindow(w)
					break
				}
			}
			return m
		}},
	}
	actions := []string{"move_right", "grow_width", "snap_left", "center", "minimize", "swap_left", "toggle_expose"}
	if !tiling {
		actions = append(actions, "maximize", "restore", "tile_columns", "cascade", "tile_maximized")
	}
	for _, action := range actions {
		steps = append(steps, windowStep{action, func(m Model) Model { return windowAction(m, action) }})
	}
	return steps
}

func windowAction(m Model, action string) Model {
	ret, _ := m.executeAction(action, tea.KeyPressMsg(tea.Key{}), "")
	return ret.(Model)
}

func closeFocusedWindow(m Model) Model {
	if w := m.wm.FocusedWindow(); w != nil {
		m.confirmClose = &ConfirmDialog{WindowID: w.ID}
	}
	ret, _ := m.confirmAccept()
	return ret.(Model)
}

// steppingModel returns a desktop with two windows and one in the dock.
func steppingModel(tiling bool) Model {
	m := setupReadyModel()
	m.animationsOn = true
	m.tilingMode = tiling
	for i := 0; i < 3; i++ {
		id := fmt.Sprintf("w%d", i)
		m.wm.AddWindow(window.NewWindow(id, id, geometry.Rect{X: 5 + 20*i, Y: 3 + 4*i, Width: 50, Height: 15}, nil))
	}
	m.minimizeWindow(m.wm.WindowByID("w1"))
	return animationFrames(m, 1000)
}

func windowStates(m Model) string {
	var states []string
	for _, w := range m.wm.Windows() {
		states = append(states, fmt.Sprintf("%s at %v minimized=%v maximized=%v snap=%q",
			w.ID, w.Rect, w.Minimized, w.IsMaximized(), w.Snap))
	}
	sort.Strings(states)
	return strings.Join(states, "\n")
}

// Where windows end up must not depend on whether the previous action was still
// being animated, also when animations are switched off in between.
func TestWindowsEndUpWhereTheLastActionPutsThem(t *testing.T) {
	for _, tiling := range []bool{false, true} {
		steps := windowSteps(tiling)
		for _, first := range steps {
			for _, second := range append(steps, windowStep{"close", closeFocusedWindow}) {
				run := func(frames int, animations bool) string {
					m := first.do(steppingModel(tiling))
					m = animationFrames(m, frames)
					m.animationsOn = animations
					m = second.do(m)
					for _, w := range m.wm.Windows() {
						running := 0
						for _, a := range m.animations {
							if a.WindowID == w.ID && !a.Done {
								running++
							}
						}
						if running > 1 {
							t.Errorf("tiling=%v, %s then %s: %d animations of one window", tiling, first.name, second.name, running)
						}
					}
					return windowStates(animationFrames(m, 1000))
				}
				want := run(1000, true)
				for _, animations := range []bool{true, false} {
					if got := run(8, animations); got != want {
						t.Errorf("tiling=%v, animations=%v, %s then quickly %s:\n%s\nwant:\n%s",
							tiling, animations, first.name, second.name, got, want)
					}
				}
			}
		}
	}
}

// On its way from and to the dock, a window has no room for its title and buttons.
func TestAnimatedWindowIsDrawnInItsFrame(t *testing.T) {
	for _, split := range []bool{false, true} {
		m := setupReadyModel()
		m.openDemoWindow()
		w := m.wm.FocusedWindow()
		if split {
			w.SplitRoot = &window.SplitNode{Dir: window.SplitHorizontal, Ratio: 0.5, Children: [2]*window.SplitNode{{TermID: w.ID}, {TermID: "other"}}}
		}
		without := RenderFrame(m.wm, m.theme, nil, map[string]geometry.Rect{w.ID: {X: -100, Width: 1, Height: 1}}, false, 0, SelectionInfo{}, false, "", 0, nil, nil, nil)
		for width := 1; width <= 60; width++ {
			rect := geometry.Rect{X: 60, Y: 20, Width: width, Height: 1 + width/4}
			buf := RenderFrame(m.wm, m.theme, nil, map[string]geometry.Rect{w.ID: rect}, false, 0, SelectionInfo{}, false, "", 0, nil, nil, nil)
			if corner := buf.Cells[rect.Y][rect.X].Char; width > 8 && corner != m.theme.BorderTopLeft {
				t.Errorf("split=%v: the corner of the window at %v is %q", split, rect, corner)
			}
			for y, row := range buf.Cells {
				for x, cell := range row {
					if !rect.Contains(geometry.Point{X: x, Y: y}) && cell.Char != without.Cells[y][x].Char {
						t.Fatalf("split=%v: the window at %v draws %q at %d,%d", split, rect, cell.Char, x, y)
					}
				}
			}
		}
	}
}

func TestNothingKeepsAWindowFromClosing(t *testing.T) {
	for _, tiling := range []bool{false, true} {
		for _, step := range windowSteps(tiling) {
			m := steppingModel(tiling)
			w := m.wm.FocusedWindow()
			m = animationFrames(closeFocusedWindow(m), 5)
			m = animationFrames(step.do(m), 1000)
			if m.wm.WindowByID(w.ID) != nil {
				t.Errorf("tiling=%v: %s brought the closed window back", tiling, step.name)
			}
		}
	}
}

// While a window is dragged or moved with the keys it is drawn where it is, not
// on its way to the place it was going to before.
func TestMovedWindowIsNotAnimated(t *testing.T) {
	m := steppingModel(false)
	w := m.wm.FocusedWindow()
	m = animationFrames(windowAction(m, "snap_left"), 5)
	x, y := w.Rect.X+8, w.Rect.Y
	ret, _ := m.Update(tea.MouseClickMsg(tea.Mouse{X: x, Y: y, Button: tea.MouseLeft}))
	m = ret.(Model)
	if !m.hasActiveAnimation(w.ID) {
		t.Error("clicking the title bar stopped the animation")
	}
	ret, _ = m.Update(tea.MouseMotionMsg(tea.Mouse{X: x + 3, Y: y + 1, Button: tea.MouseLeft}))
	m = ret.(Model)
	if r, ok := m.animatedRect(w.ID); ok {
		t.Errorf("window dragged to %v is drawn at %v", w.Rect, r)
	}
	m.drag = window.DragState{}

	for _, action := range []string{"move_left", "move_right", "move_up", "move_down", "grow_width", "shrink_width", "grow_height", "shrink_height"} {
		m = windowAction(animationFrames(windowAction(m, "center"), 5), action)
		if r, ok := m.animatedRect(w.ID); ok {
			t.Errorf("%s: window at %v is drawn at %v", action, w.Rect, r)
		}
		m = windowAction(m, "snap_right")
	}
}

func TestInterruptedAnimationDoesNotJump(t *testing.T) {
	m := steppingModel(false)
	w := m.wm.FocusedWindow()
	m = animationFrames(windowAction(m, "snap_left"), 5)
	last, _ := m.animatedRect(w.ID)
	m = windowAction(m, "snap_right")
	for m.hasActiveAnimation(w.ID) {
		r, _ := m.animatedRect(w.ID)
		if absInt(r.X-last.X) > 20 {
			t.Fatalf("window jumped from %v to %v in one frame", last, r)
		}
		last = r
		m = animationFrames(m, 1)
	}
	if absInt(w.Rect.X-last.X) > 1 {
		t.Errorf("animation ended at %v, window is at %v", last, w.Rect)
	}
}

func TestResizeEndsAnimations(t *testing.T) {
	for _, step := range windowSteps(false) {
		m := animationFrames(step.do(steppingModel(false)), 5)
		ret, _ := m.Update(tea.WindowSizeMsg{Width: 90, Height: 30})
		m = ret.(Model)
		for _, w := range m.wm.Windows() {
			if r, ok := m.animatedRect(w.ID); ok {
				t.Errorf("%s: %s at %v is still drawn at %v", step.name, w.ID, w.Rect, r)
			}
			if wa := m.wm.WorkArea(); w.Rect.Clamp(wa) != w.Rect {
				t.Errorf("%s: %s at %v is outside %v", step.name, w.ID, w.Rect, wa)
			}
		}
	}
}

// Programs learn the final size of their window, no matter which animations
// were cut short on the way.
func TestTerminalsFitWindowsAfterInterruptedAnimations(t *testing.T) {
	m := setupReadyModel()
	m.animationsOn = true
	defer m.closeAllTerminals()
	for i := 0; i < 2; i++ {
		m.openTerminalWindowWith("/bin/cat", nil, "", "")
		m = animationFrames(m, 5)
	}
	w := m.wm.FocusedWindow()
	for _, action := range []string{"snap_left", "minimize", "", "maximize", "toggle_expose", "toggle_expose", "restore", "tile_rows", "minimize", ""} {
		if action != "" {
			m = windowAction(m, action)
		} else {
			m.restoreMinimizedWindow(w)
		}
		m = animationFrames(m, 5)
	}
	m = animationFrames(m, 1000)
	for _, w := range m.wm.Windows() {
		cr, term := w.ContentRect(), m.terminals[w.ID]
		if w.Minimized || term.Width() != cr.Width || term.Height() != cr.Height {
			t.Errorf("terminal of %dx%d in a window with room for %dx%d (minimized=%v)", term.Width(), term.Height(), cr.Width, cr.Height, w.Minimized)
		}
	}
}

// feed sends messages to the model and returns what its commands send back.
func feed(m Model, msgs ...tea.Msg) (Model, []tea.Msg) {
	var replies []tea.Msg
	for _, msg := range msgs {
		ret, cmd := m.Update(msg)
		m = ret.(Model)
		cmds := []tea.Cmd{cmd}
		for len(cmds) > 0 {
			if cmds[0] != nil {
				reply := cmds[0]()
				if batch, ok := reply.(tea.BatchMsg); ok {
					cmds = append(cmds, batch...)
				} else {
					replies = append(replies, reply)
				}
			}
			cmds = cmds[1:]
		}
	}
	return m, replies
}

func TestAnimationsShareOneTick(t *testing.T) {
	m := steppingModel(false)
	var ticks []tea.Msg
	for round := 0; round < 2; round++ {
		m, ticks = feed(m,
			tea.KeyPressMsg(tea.Key{Code: 'h', Text: "h"}), tea.KeyPressMsg(tea.Key{Code: 'l', Text: "l"}),
			tea.KeyPressMsg(tea.Key{Code: 'h', Text: "h"}), tea.KeyPressMsg(tea.Key{Code: 'l', Text: "l"}))
		if len(ticks) != 1 {
			t.Fatalf("snapping left and right started %d ticks, want 1", len(ticks))
		}
		for len(ticks) > 0 {
			m, ticks = feed(m, ticks...)
		}
		if m.hasActiveAnimations() {
			t.Fatal("ticks stopped before the animation was done")
		}
	}
}

func TestTurningOnTilingMovesWindows(t *testing.T) {
	for name, prepare := range map[string]func(*Model){
		"menu": func(m *Model) {
			m.menuBar.OpenMenu(3)
			m.menuBar.HoverIndex = slices.IndexFunc(m.menuBar.Menus[3].Items, func(it menubar.MenuItem) bool { return it.Action == "toggle_tiling" })
		},
		"settings": func(m *Model) {
			m.showSettings()
			m.settings.SetItem(slices.IndexFunc(m.settings.Sections[0].Items, func(it settings.Item) bool { return it.Key == "tiling_mode" }))
		},
	} {
		m := steppingModel(false)
		prepare(&m)
		m, msgs := feed(m, tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
		if !m.tilingMode {
			t.Fatalf("%s: tiling is still off", name)
		}
		for len(msgs) > 0 {
			m, msgs = feed(m, msgs...)
		}
		for _, w := range m.wm.Windows() {
			if r, ok := m.animatedRect(w.ID); ok {
				t.Errorf("%s: %s is still drawn at %v instead of %v", name, w.ID, r, w.Rect)
			}
		}
	}
}

func TestResizesShareOneTick(t *testing.T) {
	m := setupReadyModel()
	var ticks []tea.Msg
	for round := 0; round < 2; round++ {
		started := 0
		for i := 0; i < 20; i++ {
			m, ticks = feed(m, tea.WindowSizeMsg{Width: 150 - i, Height: 45})
			started += len(ticks)
		}
		if started != 1 {
			t.Fatalf("20 resizes started %d ticks, want 1", started)
		}
		if m, ticks = feed(m, ResizeSettleTickMsg{}); len(ticks) != 1 {
			t.Fatal("ticks stopped before programs had time to redraw")
		}
		m.lastWindowSizeAt = time.Now().Add(-resizeSettleDuration)
		if m, ticks = feed(m, ticks...); len(ticks) != 0 {
			t.Fatal("ticks go on although the screen keeps its size")
		}
	}
}

func TestResizeAdjustsQuakeHeight(t *testing.T) {
	m := setupReadyModel()
	m.animationsOn = true
	defer m.closeAllTerminals()
	m.toggleQuakeTerminal()
	m = animationFrames(m, 1000)
	ret, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 60})
	m = ret.(Model)
	if m.quakeAnimH != float64(m.quakeFullHeight()) {
		t.Errorf("quake terminal is %v rows high after a resize, want %d", m.quakeAnimH, m.quakeFullHeight())
	}
}
