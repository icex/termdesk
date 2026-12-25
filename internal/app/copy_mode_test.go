package app

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/icex/termdesk/internal/terminal"
	"github.com/icex/termdesk/internal/window"
	"github.com/icex/termdesk/pkg/geometry"
)

// scrollableTerminal runs cat and fills the screen and some history.
func scrollableTerminal(t *testing.T, r geometry.Rect) *terminal.Terminal {
	t.Helper()
	term, err := terminal.New("/bin/cat", nil, r.Width, r.Height, 0, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { term.Close() })
	term.RestoreBuffer(strings.Repeat("a line of text\n", 100))
	return term
}

// scrollableModel has the windows "left" and "right", which has the focus.
func scrollableModel(t *testing.T) Model {
	t.Helper()
	m := setupReadyModel()
	m.animationsOn = false
	m.dock.SetWidth(m.width)
	for i, id := range []string{"left", "right"} {
		w := window.NewWindow(id, id, geometry.Rect{X: 60 * i, Y: 1, Width: 60, Height: 30}, nil)
		m.wm.AddWindow(w)
		m.terminals[id] = scrollableTerminal(t, w.ContentRect())
	}
	m.wm.FocusWindow("right")
	m.inputMode = ModeTerminal
	return m
}

func splitScrollableModel(t *testing.T) Model {
	t.Helper()
	m := scrollableModel(t)
	w := m.wm.WindowByID("right")
	w.SplitRoot = &window.SplitNode{Dir: window.SplitHorizontal, Ratio: 0.5, Children: [2]*window.SplitNode{
		{TermID: "right"}, {TermID: "pane"},
	}}
	w.FocusedPane = "pane"
	m.terminals["pane"] = scrollableTerminal(t, m.paneRectForTerm(w, "pane"))
	return m
}

func quakeModel(t *testing.T) Model {
	t.Helper()
	m := scrollableModel(t)
	m.quakeTerminal = scrollableTerminal(t, geometry.Rect{Width: m.width, Height: m.quakeFullHeight() - 1})
	m.terminals[quakeTermID] = m.quakeTerminal
	return m
}

func send(m Model, msgs ...tea.Msg) Model {
	for _, msg := range msgs {
		updated, _ := m.Update(msg)
		m = updated.(Model)
	}
	return m
}

func keyPress(r rune) tea.Msg { return tea.KeyPressMsg(tea.Key{Code: r, Text: string(r)}) }

func prefixed(m Model, key tea.Key) Model {
	return send(m, tea.KeyPressMsg(tea.Key{Code: 'a', Mod: tea.ModCtrl}), tea.KeyPressMsg(key))
}

func mouseAt(r geometry.Rect) tea.Mouse {
	return tea.Mouse{X: r.X + r.Width/2, Y: r.Y + r.Height/2}
}

func wheel(m Model, at tea.Mouse, buttons ...tea.MouseButton) Model {
	for _, b := range buttons {
		at.Button = b
		m = send(m, tea.MouseWheelMsg(at))
	}
	return m
}

func click(m Model, at tea.Mouse) Model {
	at.Button = tea.MouseLeft
	return send(m, tea.MouseClickMsg(at), tea.MouseReleaseMsg(at))
}

// wantLive checks that a terminal shows its output and gets the keys.
func wantLive(t *testing.T, m Model, termID string) {
	t.Helper()
	if m.inputMode != ModeTerminal {
		t.Errorf("mode is %v, want %v", m.inputMode, ModeTerminal)
	}
	focused := quakeTermID
	if !m.quakeVisible {
		w := m.wm.FocusedWindow()
		if focused = w.ID; w.IsSplit() {
			focused = w.FocusedPane
		}
	}
	if focused != termID {
		t.Errorf("%q has the focus, want %q", focused, termID)
	}
	if m.copySnapshotForWindow(termID) != nil {
		t.Errorf("%q is still showing its history", termID)
	}
}

func TestScrollingBackDownRestoresTheMode(t *testing.T) {
	for _, defaultMode := range []bool{true, false} {
		for _, mode := range []InputMode{ModeTerminal, ModeNormal} {
			m := scrollableModel(t)
			m.defaultTerminalMode = defaultMode
			m.inputMode = mode
			at := mouseAt(m.wm.FocusedWindow().Rect)
			m = wheel(m, at, tea.MouseWheelUp)
			if m.inputMode != ModeCopy || m.scrollOffset != 3 {
				t.Fatalf("after scrolling up: mode %v, offset %d", m.inputMode, m.scrollOffset)
			}
			m = wheel(m, at, tea.MouseWheelDown, tea.MouseWheelDown)
			if m.inputMode != mode || m.copySnapshot != nil {
				t.Errorf("default_terminal_mode %v: %v became %v (frozen %v)", defaultMode, mode, m.inputMode, m.copySnapshot != nil)
			}
		}
	}
}

// Something may lie on the keyboard.
func TestCopyModeEndlessCount(t *testing.T) {
	for _, key := range []tea.Key{letter('h'), letter('j'), letter('k'), letter('l'), {Code: tea.KeyPgUp}, {Code: tea.KeyPgDown}, {Code: 'u', Mod: tea.ModCtrl}, {Code: 'd', Mod: tea.ModCtrl}} {
		m := scrollableModel(t)
		move := func(count string) (at geometry.Point) {
			m.exitCopyMode()
			m.enterCopyModeForFocusedWindow()
			m = typeKeys(m, "5k5l")
			m = pressKeys(typeKeys(m, count), key)
			return geometry.Point{X: m.copyCursorX, Y: m.copyCursorY}
		}
		want := move("999")
		for digits := 10; digits < 25; digits++ {
			start := time.Now()
			if got := move(strings.Repeat("9", digits)); got != want {
				t.Errorf("%v after %d digits moves to %v, want %v", key, digits, got, want)
			}
			if time.Since(start) > time.Second {
				t.Fatalf("%v after %d digits takes %v", key, digits, time.Since(start))
			}
		}
	}
}

func TestCopyModeCountReachesTheStartOfTheHistory(t *testing.T) {
	m := scrollableModel(t)
	term := m.terminals["right"]
	term.RestoreBuffer(strings.Repeat("a line of text\n", 12000)) // more than it keeps
	m.enterCopyModeForFocusedWindow()
	m = pressKeys(typeKeys(m, "99999"), letter('k'))
	if want := term.ScrollbackLen(); m.scrollOffset != want || want < 5000 {
		t.Errorf("moved up %d lines, the history has %d", m.scrollOffset, want)
	}
}

func TestQuakeKeepsTheModeOfTheWindows(t *testing.T) {
	for _, mode := range []InputMode{ModeTerminal, ModeNormal, ModeCopy} {
		m := quakeModel(t)
		m.defaultTerminalMode = false
		if m.inputMode = mode; mode == ModeCopy {
			m.inputMode = ModeTerminal
			m = wheel(m, mouseAt(m.wm.FocusedWindow().Rect), tea.MouseWheelUp)
		}
		toggle := tea.KeyPressMsg(tea.Key{Code: '`', Mod: tea.ModCtrl})
		m = send(m, toggle)
		wantLive(t, m, quakeTermID)
		m = send(m, toggle)
		if m.inputMode != mode || (m.copySnapshot != nil) != (mode == ModeCopy) {
			t.Errorf("%v became %v (frozen %v)", mode, m.inputMode, m.copySnapshot != nil)
		}
	}
}

// Nobody waits for the end of the animation before typing.
func TestTypingWhileQuakeOpens(t *testing.T) {
	toggle := tea.Key{Code: '`', Mod: tea.ModCtrl}
	for name, keys := range map[string][]tea.Key{
		"toggle":            {toggle},
		"prefix and toggle": {{Code: 'a', Mod: tea.ModCtrl}, toggle},
	} {
		t.Run(name, func(t *testing.T) {
			m := clipboardModel(t)
			m.animationsOn = true
			quake, err := terminal.New("/bin/cat", nil, m.width, m.quakeFullHeight()-1, 0, 0, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			run(t, quake)
			m.quakeTerminal, m.terminals[quakeTermID] = quake, quake
			m = pressKeys(m, keys...)
			if !m.quakeAnimating() {
				t.Fatal("there is no animation")
			}
			windows := m.wm.Count()
			m = typeKeys(m, "now")
			waitForText(t, quake, "now")
			if m.wm.Count() != windows {
				t.Error("n has opened a window")
			}
		})
	}
}

func TestQuakeScrollback(t *testing.T) {
	toggle := tea.KeyPressMsg(tea.Key{Code: '`', Mod: tea.ModCtrl})
	inQuake := tea.Mouse{X: 20, Y: 5}
	m := send(quakeModel(t), toggle)

	m = wheel(m, inQuake, tea.MouseWheelUp)
	if m.inputMode != ModeCopy || m.copySnapshotForWindow(quakeTermID) == nil || m.scrollOffset != 3 {
		t.Fatalf("after scrolling up: mode %v, offset %d", m.inputMode, m.scrollOffset)
	}
	wantLive(t, wheel(m, inQuake, tea.MouseWheelDown, tea.MouseWheelDown), quakeTermID)

	m = send(m, toggle)
	wantLive(t, m, "right")
	wantLive(t, send(m, toggle), quakeTermID)
}

func TestQuakeExit(t *testing.T) {
	toggle := tea.KeyPressMsg(tea.Key{Code: '`', Mod: tea.ModCtrl})
	exit := PtyClosedMsg{WindowID: quakeTermID}
	for name, msgs := range map[string][]tea.Msg{
		"open":     {toggle, exit},
		"hidden":   {toggle, toggle, exit},
		"scrolled": {toggle, tea.MouseWheelMsg(tea.Mouse{X: 20, Y: 5, Button: tea.MouseWheelUp}), exit},
	} {
		t.Run(name, func(t *testing.T) {
			m := send(quakeModel(t), msgs...)
			if m.quakeTerminal != nil {
				t.Fatal("the terminal was not closed")
			}
			wantLive(t, m, "right")
		})
	}
}

func TestDoublePrefixInQuake(t *testing.T) {
	m := send(quakeModel(t), tea.KeyPressMsg(tea.Key{Code: '`', Mod: tea.ModCtrl}))
	m = prefixed(m, tea.Key{Code: 'a', Mod: tea.ModCtrl})
	if m.prefixPending {
		t.Error("the prefix is still pending")
	}
	wantLive(t, m, quakeTermID)
}

func TestLeavingCopyMode(t *testing.T) {
	resize := tea.WindowSizeMsg{Width: 100, Height: 35}
	for name, msg := range map[string]tea.Msg{
		"resize": resize, "host focus": tea.FocusMsg{}, "i": keyPress('i'),
	} {
		t.Run(name, func(t *testing.T) {
			m := scrollableModel(t)
			m.defaultTerminalMode = false
			m = prefixed(m, tea.Key{Code: 'c', Text: "c"})
			if m.inputMode != ModeCopy {
				t.Fatalf("mode is %v", m.inputMode)
			}
			wantLive(t, send(m, msg), "right")
		})
	}
	t.Run("prefix Esc", func(t *testing.T) {
		m := prefixed(scrollableModel(t), tea.Key{Code: 'c', Text: "c"})
		m = prefixed(m, tea.Key{Code: tea.KeyEscape})
		if m.inputMode != ModeNormal || m.copySnapshot != nil {
			t.Errorf("mode %v, frozen %v", m.inputMode, m.copySnapshot != nil)
		}
	})
}

// dockItem returns a point on the dock item of a window.
func dockItem(t *testing.T, m Model, id string) tea.Mouse {
	t.Helper()
	m.updateDockRunning()
	m.View()
	for x := range m.width {
		if i := m.dock.ItemAtX(x); i >= 0 && i < len(m.dock.Items) && m.dock.Items[i].WindowID == id {
			return tea.Mouse{X: x + 1, Y: m.height - 1}
		}
	}
	t.Fatalf("%q is not in the dock", id)
	return tea.Mouse{}
}

func TestCopyModeEndsWhenTheFocusMoves(t *testing.T) {
	tests := []struct {
		name string
		move func(m Model) Model
		want string
	}{
		{"window number", func(m Model) Model { return prefixed(m, tea.Key{Code: '1', Text: "1"}) }, "left"},
		{"dock", func(m Model) Model { return click(m, dockItem(t, m, "left")) }, "left"},
		{"dock and back", func(m Model) Model {
			m = click(m, dockItem(t, m, "left"))
			return click(m, dockItem(t, m, "right"))
		}, "pane"},
		{"other window", func(m Model) Model { return click(m, mouseAt(m.wm.WindowByID("left").Rect)) }, "left"},
		{"other pane", func(m Model) Model {
			return click(m, mouseAt(m.paneRectForTerm(m.wm.FocusedWindow(), "right")))
		}, "right"},
		{"next pane", func(m Model) Model { return prefixed(m, tea.Key{Code: 'o', Text: "o"}) }, "right"},
		{"pane to the left", func(m Model) Model { return prefixed(m, tea.Key{Code: tea.KeyLeft}) }, "right"},
		{"closed pane", func(m Model) Model { return prefixed(m, tea.Key{Code: 'x', Text: "x"}) }, "right"},
		{"minimized", func(m Model) Model { return prefixed(m, tea.Key{Code: 'm', Text: "m"}) }, "left"},
	}
	for _, tt := range tests {
		for _, defaultMode := range []bool{true, false} {
			t.Run(tt.name, func(t *testing.T) {
				m := splitScrollableModel(t)
				m.defaultTerminalMode = defaultMode
				m = wheel(m, mouseAt(m.paneRectForTerm(m.wm.FocusedWindow(), "pane")), tea.MouseWheelUp)
				if m.inputMode != ModeCopy || m.copySnapshotForWindow("pane") == nil {
					t.Fatalf("copy mode did not start: %v", m.inputMode)
				}
				if tt.name == "minimized" && !defaultMode {
					t.Skip("the next window gets the focus in Normal mode")
				}
				wantLive(t, tt.move(m), tt.want)
			})
		}
	}
}

func TestQuickSwitchKeepsCopyMode(t *testing.T) {
	m := scrollableModel(t)
	m = wheel(m, mouseAt(m.wm.FocusedWindow().Rect), tea.MouseWheelUp)
	next := tea.KeyPressMsg(tea.Key{Code: ']', Mod: tea.ModAlt})
	m = send(m, next)
	wantLive(t, m, "left")
	if m.copySnapshotForWindow("right") == nil || m.scrollOffset != 3 {
		t.Error("the other window lost its place")
	}
	if m = send(m, next); m.inputMode != ModeCopy || m.scrollOffset != 3 {
		t.Errorf("back in the window: mode %v, offset %d", m.inputMode, m.scrollOffset)
	}
}

func TestWheelScrollsWhatIsUnderThePointer(t *testing.T) {
	for _, tt := range []struct{ under, focused string }{{"left", "pane"}, {"right", "pane"}} {
		m := splitScrollableModel(t)
		area := m.wm.WindowByID("left").Rect
		if tt.under == "right" {
			area = m.paneRectForTerm(m.wm.FocusedWindow(), "right")
		}
		up := tea.MouseWheelUp
		m = wheel(m, mouseAt(area), up, up, up, up)
		if m.copySnapshotForWindow(tt.under) == nil || m.scrollOffset != 12 {
			t.Errorf("%q: scrolled back %d lines, want 12", tt.under, m.scrollOffset)
		}
		wantLive(t, m, tt.focused)
		down := tea.MouseWheelDown
		if m = wheel(m, mouseAt(area), down, down, down, down, down); m.copySnapshot != nil {
			t.Errorf("%q is still showing its history", tt.under)
		}
		wantLive(t, m, tt.focused)
	}
}

func chooseFromContextMenu(t *testing.T, m Model, at tea.Mouse, action string) (Model, tea.Cmd) {
	t.Helper()
	at.Button = tea.MouseRight
	m = send(m, tea.MouseClickMsg(at), tea.MouseReleaseMsg(at))
	if m.contextMenu == nil || !m.contextMenu.Visible {
		t.Fatal("no context menu")
	}
	for i, item := range m.contextMenu.Items {
		if item.Action == action {
			updated, cmd := m.Update(tea.MouseClickMsg(tea.Mouse{
				X: m.contextMenu.X + 2, Y: m.contextMenu.Y + 1 + i, Button: tea.MouseLeft,
			}))
			return updated.(Model), cmd
		}
	}
	t.Fatalf("the menu has no %q", action)
	return m, nil
}

func TestCopyModeContextMenu(t *testing.T) {
	m := splitScrollableModel(t)
	m.terminals["pane"].RestoreBuffer("\x1b[2J\x1b[Hcopy this text")
	pane := m.paneRectForTerm(m.wm.FocusedWindow(), "pane")
	from := tea.Mouse{X: pane.X, Y: pane.Y, Button: tea.MouseLeft}
	to := from
	to.X += len("copy this") - 1
	m = send(m, tea.MouseClickMsg(from), tea.MouseMotionMsg(to), tea.MouseReleaseMsg(to))
	if m.inputMode != ModeCopy || !m.selActive {
		t.Fatalf("dragging selected nothing: mode %v", m.inputMode)
	}

	copied, cmd := chooseFromContextMenu(t, m, mouseAt(pane), "copy_selection")
	if got := copied.clipboard.Paste(); got != "copy this" || cmd == nil {
		t.Errorf("copied %q, told the host terminal: %v", got, cmd != nil)
	}
	wantLive(t, copied, "pane")

	all, _ := chooseFromContextMenu(t, m, mouseAt(pane), "select_all")
	if all, _ = chooseFromContextMenu(t, all, mouseAt(pane), "copy_selection"); !strings.Contains(all.clipboard.Paste(), "copy this text") {
		t.Errorf("Select All and Copy copied %q", all.clipboard.Paste())
	}

	cleared, _ := chooseFromContextMenu(t, m, mouseAt(pane), "clear_selection")
	if cleared.selActive || cleared.inputMode != ModeCopy {
		t.Errorf("after Clear Selection: selected %v, mode %v", cleared.selActive, cleared.inputMode)
	}
}

func TestCopySearchFromMenu(t *testing.T) {
	m := splitScrollableModel(t)
	updated, _ := m.executeMenuAction("copy_search_backward")
	m = updated.(Model)
	if m.copySnapshotForWindow("pane") == nil || !m.copySearchActive || m.copySearchDir != -1 {
		t.Errorf("searching %v in direction %d, focused pane %v", m.copySearchActive, m.copySearchDir, m.copySnapshotForWindow("pane") != nil)
	}
	m = wheel(m, mouseAt(m.wm.FocusedWindow().Rect), tea.MouseWheelUp, tea.MouseWheelUp)
	updated, _ = m.executeMenuAction("copy_search_forward")
	if m = updated.(Model); m.scrollOffset != 6 || m.copySearchDir != 1 {
		t.Errorf("lost the place: offset %d, direction %d", m.scrollOffset, m.copySearchDir)
	}
}

// copyModeWith starts copy mode at the top of a terminal showing the text, on
// the screen or scrolled off it.
func copyModeWith(t *testing.T, text string, scrolledOff bool) Model {
	t.Helper()
	m := scrollableModel(t)
	term, err := terminal.New("/bin/cat", nil, 58, 28, 0, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { term.Close() })
	if scrolledOff {
		term.RestoreBuffer(text + strings.Repeat("\n", 20))
		term.Resize(58, 5) // the lines above go into the history
	} else {
		term.RestoreBuffer(text)
	}
	m.terminals["right"] = term
	m.enterCopyModeForWindow("right")
	if (m.copySnapshot.ScrollbackLen() > 0) != scrolledOff {
		t.Fatalf("%d lines in the history", m.copySnapshot.ScrollbackLen())
	}
	return typeKeys(m, "gg")
}

// typeKeys types text, with \r for Enter.
func typeKeys(m Model, keys string) Model {
	for _, r := range keys {
		if r == '\r' {
			m = send(m, tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
		} else {
			m = send(m, keyPress(r))
		}
	}
	return m
}

func TestCopyModeWideCharacters(t *testing.T) {
	const line0 = "你好世界 needle (tail)"
	const line1 = "ok 🎉🎉 done e\u0301te\u0301 x"
	for _, tt := range []struct {
		keys string
		x, y int
		want string // the selected text
	}{
		{"v$", 21, 0, line0},
		{"$v0", 0, 0, line0},
		{"vl", 2, 0, "你好"},
		{"vllh", 2, 0, "你好"},
		{"wv$", 21, 0, "needle (tail)"},
		{"wve", 14, 0, "needle"},
		{"$v%", 16, 0, "(tail)"},
		{"$vb", 17, 0, "tail)"},
		{"jvww", 8, 1, "ok 🎉🎉 d"},
		{"jv$", 17, 1, line1},
		{"j$bve", 15, 1, "e\u0301te\u0301"},
		{"j$vk", 17, 0, "tail)\n" + line1},
		{"jwvkl", 4, 0, "世界 needle (tail)\nok 🎉"},
		{"/needle\rve", 14, 0, "needle"},
		{"/好世\rvl", 4, 0, "好世"},
		{"/done\rv$", 17, 1, "done e\u0301te\u0301 x"},
		{"/te\u0301\rve", 15, 1, "te\u0301"},
	} {
		for _, scrolledOff := range []bool{false, true} {
			m := typeKeys(copyModeWith(t, line0+"\n"+line1, scrolledOff), tt.keys)
			if m.copyCursorX != tt.x || m.copyCursorY != tt.y {
				t.Errorf("%q: cursor at column %d of line %d, want %d of %d", tt.keys, m.copyCursorX, m.copyCursorY, tt.x, tt.y)
			}
			if got := typeKeys(m, "y").clipboard.Paste(); got != tt.want {
				t.Errorf("%q: copied %q, want %q (scrolled off: %v)", tt.keys, got, tt.want, scrolledOff)
			}
		}
	}
	if got := typeKeys(copyModeWith(t, line0+"\n"+line1, false), "jY").clipboard.Paste(); got != line1 {
		t.Errorf("Y copied %q", got)
	}
}

func TestCopyModeSearch(t *testing.T) {
	m := copyModeWith(t, "error 1\nerror 2\nȺȾȺȾ error 3\nother", false)
	steps := []struct {
		keys string
		x, y int
	}{
		{"/e", 0, 0}, {"rro", 0, 0}, {"r\r", 0, 0}, // typing on refines the match
		{"n", 0, 1}, {"n", 5, 2}, {"n", 0, 0}, {"N", 5, 2},
		{"?o", 8, 2}, {"\r", 8, 2}, {"n", 3, 1}, {"N", 8, 2}, {"n", 3, 1},
		{"/error 3", 5, 2}, {"\r", 5, 2},
	}
	for _, s := range steps {
		m = typeKeys(m, s.keys)
		if m.copyCursorX != s.x || m.copyCursorY != s.y {
			t.Fatalf("after %q: cursor at column %d of line %d, want %d of %d", s.keys, m.copyCursorX, m.copyCursorY, s.x, s.y)
		}
	}
	m = typeKeys(copyModeWith(t, "one\ntwo\nthree", false), "/th")
	m = send(m, tea.KeyPressMsg(tea.Key{Code: tea.KeyBackspace}))
	if m.copyCursorY != 1 {
		t.Errorf("after deleting the h of /th: line %d, want 1", m.copyCursorY)
	}
}

func TestSearchHighlightsWideCharacters(t *testing.T) {
	const text = "e\u0301 你好 needle NEEDLE ȺneedleȾ"
	for query, want := range map[string]string{
		"needle":  ".......xxxxxx.xxxxxx..xxxxxx.",
		"你好":      "..x.x........................",
		"ⱥN":      ".....................xx......",
		"needle ": ".......xxxxxxxxxxxxxx........",
	} {
		m := typeKeys(copyModeWith(t, text, false), "/"+query+"\r")
		area := m.terminalArea("right")
		buf := NewBuffer(m.width, m.height, "#000000")
		renderSearchHighlights(buf, area, m.copySnapshot, m.scrollOffset, query, m.theme)
		got := ""
		for x := range len(want) {
			if buf.Cells[area.Y][area.X+x].Bg == m.theme.C().AccentColor {
				got += "x"
			} else {
				got += "."
			}
		}
		if got != want {
			t.Errorf("%q:\n got %s\nwant %s", query, got, want)
		}
	}
}
