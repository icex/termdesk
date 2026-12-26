package app

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/icex/termdesk/internal/settings"
	"github.com/icex/termdesk/internal/terminal"
	"github.com/icex/termdesk/internal/window"
	"github.com/icex/termdesk/pkg/geometry"
)

func clipboardModel(t *testing.T) Model {
	t.Helper()
	m := setupReadyModel()
	w := window.NewWindow("clipboard-test", "Clipboard", geometry.Rect{X: 0, Y: 1, Width: 50, Height: 12}, nil)
	m.wm.AddWindow(w)
	m.wm.FocusWindow(w.ID)
	term, err := terminal.New("/bin/cat", nil, 48, 10, 0, 0, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { term.Close() })
	m.terminals[w.ID] = term
	m.inputMode = ModeTerminal
	return m
}

func TestClipboardPasteRequiresUserRequest(t *testing.T) {
	m := clipboardModel(t)
	m.clipboard.Copy("saved")
	updated, _ := m.Update(tea.ClipboardMsg{Content: "unsolicited", Selection: 'c'})
	m = updated.(Model)
	if m.clipboard.Paste() != "saved" {
		t.Fatal("unsolicited clipboard reply changed saved text")
	}
	if m.requestClipboardPaste() == nil || m.pasteRequest == nil {
		t.Fatal("explicit paste did not request the host clipboard")
	}
	updated, _ = m.Update(tea.ClipboardMsg{Content: "new host clipboard", Selection: 'c'})
	m = updated.(Model)
	if m.pasteRequest != nil || m.clipboard.Paste() != "new host clipboard" {
		t.Fatal("host clipboard response did not complete paste or refresh history")
	}
}

func TestClipboardPasteTimeoutAndLateReply(t *testing.T) {
	m := clipboardModel(t)
	m.clipboard.Copy("fallback")
	m.requestClipboardPaste()
	generation := m.pasteRequest.generation
	updated, _ := m.Update(ClipboardTimeoutMsg{generation: generation + 1})
	m = updated.(Model)
	if m.pasteRequest == nil {
		t.Fatal("stale timer cancelled a current paste")
	}
	updated, _ = m.Update(ClipboardTimeoutMsg{generation: generation})
	m = updated.(Model)
	if m.pasteRequest != nil {
		t.Fatal("timed out paste remained pending")
	}
	updated, _ = m.Update(tea.ClipboardMsg{Content: "late", Selection: 'c'})
	m = updated.(Model)
	if m.clipboard.Paste() != "fallback" {
		t.Fatal("late response replaced clipboard after timeout")
	}
}

// On a slow connection a long text takes its time.
func TestClipboardPasteWaitsForSlowAnswer(t *testing.T) {
	m := clipboardModel(t)
	m.clipboard.Copy("fallback")
	m.requestClipboardPaste()
	timeout := ClipboardTimeoutMsg{generation: m.pasteRequest.generation}
	timeout.Arriving = true
	updated, again := m.Update(timeout)
	m = updated.(Model)
	if m.pasteRequest == nil || again == nil {
		t.Fatal("the answer is not waited for")
	}
	if msg, _ := again().(ClipboardTimeoutMsg); msg.generation != timeout.generation || msg.Arriving {
		t.Fatalf("after a while comes %+v", msg)
	}
	updated, _ = m.Update(tea.ClipboardMsg{Content: "a long text", Selection: 'c'})
	m = updated.(Model)
	if m.pasteRequest != nil || m.clipboard.Paste() != "a long text" {
		t.Error("the answer is not pasted")
	}

	// It is broken off. The text that was copied before is not what the user wants.
	m.requestClipboardPaste()
	timeout.generation = m.pasteRequest.generation
	updated, _ = m.Update(timeout)
	timeout.Arriving = false
	updated, _ = updated.(Model).Update(timeout)
	m = updated.(Model)
	if m.pasteRequest != nil || len(m.notifications.History()) != 1 {
		t.Error("the user is not told that there is no text")
	}
}

func TestNativePasteCancelsClipboardRead(t *testing.T) {
	m := clipboardModel(t)
	m.requestClipboardPaste()
	updated, _ := m.Update(tea.PasteMsg{Content: "native terminal paste"})
	m = updated.(Model)
	if m.pasteRequest != nil || m.clipboard.Paste() != "native terminal paste" {
		t.Fatal("native paste did not cancel pending read and refresh fallback")
	}
}

func TestPasteShortcutsAndLiteralControlV(t *testing.T) {
	for _, key := range []tea.Key{
		{Code: tea.KeyInsert, Mod: tea.ModShift},
		{Code: 'v', Mod: tea.ModCtrl | tea.ModShift},
	} {
		m := clipboardModel(t)
		updated, cmd := m.handleKeyPress(tea.KeyPressMsg(key))
		if updated.(Model).pasteRequest == nil || cmd == nil {
			t.Fatalf("%s did not request text paste", key.String())
		}
	}
	m := clipboardModel(t)
	updated, _ := m.handleKeyPress(tea.KeyPressMsg{Code: 'v', Mod: tea.ModCtrl})
	if updated.(Model).pasteRequest != nil {
		t.Fatal("Ctrl+V was stolen from the child app")
	}
}

func TestEmptyClipboardReplyDoesNotPasteStaleFallback(t *testing.T) {
	m := clipboardModel(t)
	m.clipboard.Copy("stale saved text")
	m.requestClipboardPaste()
	generation := m.pasteGeneration
	updated, _ := m.Update(tea.ClipboardMsg{Selection: 'p', Content: "primary"})
	m = updated.(Model)
	if m.pasteRequest == nil {
		t.Fatal("primary-selection reply satisfied a system clipboard request")
	}
	updated, _ = m.Update(tea.ClipboardMsg{Selection: 'c'})
	m = updated.(Model)
	if m.pasteRequest != nil {
		t.Fatal("empty but valid reply left a stale fallback armed")
	}
	updated, _ = m.Update(ClipboardTimeoutMsg{generation: generation})
	m = updated.(Model)
	if len(m.notifications.History()) != 1 {
		t.Fatal("empty clipboard was not reported exactly once")
	}
}

// A closed context menu stays allocated. While it counted as an overlay, one
// right-click blocked pasting and hid images for the rest of the session.
func TestPasteFromContextMenu(t *testing.T) {
	m := clipboardModel(t)
	term := m.pasteTarget()
	go term.ReadPtyLoop()
	m.inputMode = ModeCopy
	updated, _ := m.Update(tea.MouseClickMsg{X: 5, Y: 5, Button: tea.MouseRight})
	m = updated.(Model)
	for i, item := range m.contextMenu.Items {
		if item.Action == "paste" {
			updated, _ = m.Update(tea.MouseClickMsg{X: m.contextMenu.X + 2, Y: m.contextMenu.Y + 1 + i, Button: tea.MouseLeft})
			m = updated.(Model)
			break
		}
	}
	if m.pasteRequest == nil {
		t.Fatal("the menu entry did not request a paste")
	}
	if m.hasActiveOverlay() {
		t.Error("the closed menu still counts as an overlay")
	}
	updated, _ = m.Update(tea.ClipboardMsg{Content: "from the menu", Selection: 'c'})
	m = updated.(Model)
	for deadline := time.Now().Add(3 * time.Second); !strings.Contains(term.Render(), "from the menu"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the text did not reach the terminal")
		}
	}
}

func TestOverlaysTakeInputBeforeQuake(t *testing.T) {
	m := clipboardModel(t)
	quake, err := terminal.New("/bin/cat", nil, m.width, 20, 0, 0, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { quake.Close() })
	go quake.ReadPtyLoop()
	m.quakeTerminal, m.quakeVisible = quake, true
	m.quakeAnimH, m.quakeTargetH = 21, 21
	press := func(key tea.Key) {
		t.Helper()
		updated, _ := m.Update(tea.KeyPressMsg(key))
		m = updated.(Model)
	}

	m.clipboard.Copy("older entry")
	m.clipboard.Copy("newer entry")
	m.clipboard.ShowHistory()
	press(tea.Key{Code: tea.KeyDown})
	if m.clipboard.SelectedIdx != 1 {
		t.Errorf("Down did not reach the clipboard history: selected %d", m.clipboard.SelectedIdx)
	}
	press(tea.Key{Code: tea.KeyEnter})
	if m.clipboard.Visible {
		t.Error("Enter did not reach the clipboard history")
	}
	for deadline := time.Now().Add(3 * time.Second); !strings.Contains(quake.Render(), "older entry"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the entry was not pasted into the quake terminal: %q", quake.Render())
		}
	}

	m.settings.Show()
	bounds := m.settings.Bounds(m.width, m.height)
	item := tea.MouseClickMsg{X: bounds.X + 3, Y: bounds.Y + 1 + settings.ItemStartRow + 2, Button: tea.MouseLeft}
	if item.Y >= 20 {
		t.Fatalf("the setting is not in front of the quake terminal")
	}
	updated, _ := m.Update(item)
	m = updated.(Model)
	if m.settings.ActiveItem != 2 {
		t.Error("the click did not reach the settings panel")
	}
}

func TestClipboardNamesAreShown(t *testing.T) {
	m := setupReadyModel()
	m.clipboard.Copy("the text")
	m.clipboard.ShowHistory()
	shown := func() string {
		m.cache.updateGen++
		_, line, _ := strings.Cut(normalizeViewText(renderViewString(m)), "▸ ")
		line, _, _ = strings.Cut(line, "│")
		return strings.TrimSpace(line)
	}
	m = typeKeys(m, "nžluťoučký\r")
	if got := shown(); got != "[žluťoučký] the text" {
		t.Errorf("the entry with a name is shown as %q", got)
	}
	m = typeKeys(m, "N")
	if got := shown(); got != "the text" {
		t.Errorf("the entry without a name is shown as %q", got)
	}
}
