package app

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/cvt"
	uv "github.com/charmbracelet/ultraviolet"

	"github.com/icex/termdesk/internal/terminal"
	"github.com/icex/termdesk/internal/window"
	"github.com/icex/termdesk/pkg/geometry"
)

// printer is a terminal device whose program prints what a test tells it to.
type printer struct {
	output bytes.Buffer
	input  chan string // what the program receives
	term   *terminal.Terminal
}

func (p *printer) Read(b []byte) (int, error)     { return p.output.Read(b) }
func (p *printer) Write(b []byte) (int, error)    { p.input <- string(b); return len(b), nil }
func (p *printer) Resize(rows, cols uint16) error { return nil }
func (p *printer) Close() error                   { return nil }
func (p *printer) Signal(os.Signal) error         { return nil }
func (p *printer) Pid() int                       { return 0 }
func (p *printer) Fd() uintptr                    { return 0 }
func (p *printer) SetDeadline(time.Time) error    { return nil }

func (p *printer) print(text string) {
	p.output.WriteString(strings.ReplaceAll(text, "\n", "\r\n"))
	p.term.ReadPtyLoop() // returns at the end of the output
}

// openPrinter opens a focused window with a printer.
func openPrinter(t *testing.T, m *Model) (*window.Window, *printer) {
	t.Helper()
	w := window.NewWindow("printer", "Printer", geometry.Rect{X: 2, Y: 2, Width: 60, Height: 20}, nil)
	m.wm.AddWindow(w)
	m.wm.FocusWindow(w.ID)
	cr := w.ContentRect()
	p := &printer{input: make(chan string, 256)}
	p.term = terminal.NewWithDeps(p, cvt.NewSafeEmulator(cr.Width, cr.Height), cr.Width, cr.Height)
	t.Cleanup(func() { p.term.Close() })
	m.terminals[w.ID] = p.term
	m.inputMode = ModeTerminal
	return w, p
}

// typed returns what the program receives when the host sends keys to termdesk.
func (p *printer) typed(t *testing.T, m *Model, host string) string {
	t.Helper()
	const end = "|"
	for _, keys := range []string{host, end} {
		for b := []byte(keys); len(b) > 0; {
			var d uv.EventDecoder
			n, ev := d.Decode(b)
			b = b[n:]
			if k, ok := ev.(uv.KeyPressEvent); ok {
				*m = update(*m, tea.KeyPressMsg(k))
			}
		}
	}
	for got := ""; ; {
		select {
		case s := <-p.input:
			got += s
		case <-time.After(20 * time.Second):
			t.Fatalf("%q: the program received only %q", host, got)
		}
		if s, ok := strings.CutSuffix(got, end); ok {
			return s
		}
	}
}

func update(m Model, msg tea.Msg) Model {
	u, _ := m.Update(msg)
	return u.(Model)
}

// exitWatcher is a program that passes on the ends of terminals and ignores
// everything else.
type exitWatcher chan PtyClosedMsg

func (w exitWatcher) Init() tea.Cmd { return nil }
func (w exitWatcher) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if msg, ok := msg.(PtyClosedMsg); ok {
		w <- msg
	}
	return w, nil
}
func (w exitWatcher) View() tea.View { return tea.NewView("") }

func TestLastOutputIsShownWhenProgramExits(t *testing.T) {
	exits := make(exitWatcher, 1)
	p := tea.NewProgram(exits, tea.WithInput(nil), tea.WithOutput(io.Discard), tea.WithoutSignals())
	go p.Run()
	defer p.Kill()

	m := setupReadyModel()
	m.SetProgram(p)
	m.openTerminalWindowWith("/bin/sh", []string{"-c", "seq 1 300000; echo BUILD FAILED"}, "", "")
	defer m.closeAllTerminals()
	m = completeAnimations(m)
	select {
	case msg := <-exits:
		m = update(m, msg)
	case <-time.After(60 * time.Second):
		t.Fatal("the end of the program was not reported")
	}
	content := m.View().Content
	if !strings.Contains(content, "[exited]") || !strings.Contains(content, "BUILD FAILED") {
		t.Errorf("exited window does not show the last output: %v", m.terminals[m.wm.FocusedWindow().ID].CaptureBufferText())
	}
}

func TestCopyModeSurvivesErasedHistory(t *testing.T) {
	m := setupReadyModel()
	w, p := openPrinter(t, &m)
	for i := range 100 {
		p.print(fmt.Sprintf("line %d\n", i))
	}
	cr := w.ContentRect()
	wheel := tea.MouseWheelMsg{X: cr.X + 1, Y: cr.Y + 1, Button: tea.MouseWheelUp}
	for range 10 {
		m = update(m, wheel)
	}
	if m.inputMode != ModeCopy || !strings.Contains(m.View().Content, "line 60") {
		t.Fatal("scrolling up does not show older lines")
	}
	p.print("\x1b[2J\x1b[3J\x1b[Hfresh start\n")
	if !strings.Contains(m.View().Content, "line 60") {
		t.Error("the lines being read disappeared")
	}
	m = update(m, tea.KeyPressMsg(tea.Key{Code: 'q', Text: "q"}))
	if content := m.View().Content; !strings.Contains(content, "fresh start") || strings.Contains(content, "line ") {
		t.Error("the new screen is not shown after copy mode")
	}
	m.inputMode = ModeTerminal
	for range 10 {
		m = update(m, wheel)
	}
	if strings.Contains(m.View().Content, "line ") {
		t.Error("erased lines can still be scrolled to")
	}
}

func TestRotatedPhoneKeepsLongLines(t *testing.T) {
	m := setupReadyModel()
	w, p := openPrinter(t, &m)
	window.Maximize(w, m.wm.WorkArea())
	m = update(m, tea.WindowSizeMsg{Width: 50, Height: 60})
	var lines []string
	for i := range 20 {
		lines = append(lines, fmt.Sprintf("start %d %s end", i, strings.Repeat("x", 80)))
	}
	text := strings.Join(lines, "\n") + "\n$"
	p.print(text)
	m = update(m, tea.WindowSizeMsg{Width: 120, Height: 18})
	if got := p.term.CaptureFullBuffer(1000); p.term.ScrollbackLen() == 0 || got != text {
		t.Errorf("a %dx%d terminal with %d lines of history holds\n%s", p.term.Width(), p.term.Height(), p.term.ScrollbackLen(), got)
	}
}

func TestKeysReachPrograms(t *testing.T) {
	for _, tt := range []struct {
		name string
		// What hosts send for the key: plain characters, CSI u or
		// modifyOtherKeys. Termdesk asks for both extended encodings.
		host []string
		// What programs receive that asked for nothing, for modifyOtherKeys
		// level 1 or 2, or for the kitty protocol.
		legacy, level1, level2, kitty string
	}{
		{"Backspace", []string{"\x7f"}, "\x7f", "\x7f", "\x7f", "\x7f"},
		{"Shift+Backspace", []string{"\x1b[127;2u", "\x1b[27;2;127~"}, "\x7f", "\x7f", "\x1b[27;2;127~", "\x1b[127;2u"},
		{"Shift+Backspace, Caps Lock", []string{"\x1b[127;66u"}, "\x7f", "\x7f", "\x1b[27;2;127~", "\x1b[127;66u"},
		{"Alt+Shift+Backspace", []string{"\x1b[127;4u"}, "\x1b\x7f", "\x1b\x7f", "\x1b[27;4;127~", "\x1b[127;4u"},
		{"Ctrl+Backspace", []string{"\x1b[127;5u"}, "\b", "\b", "\b", "\x1b[127;5u"},
		{"Ctrl+Alt+Backspace", []string{"\x1b[127;7u"}, "\x1b\b", "\x1b\b", "\x1b[27;7;8~", "\x1b[127;7u"},
		{"Escape", []string{"\x1b", "\x1b[27u"}, "\x1b", "\x1b", "\x1b", "\x1b[27u"},
		{"Shift+Escape", []string{"\x1b[27;2u", "\x1b[27;2;27~"}, "\x1b", "\x1b", "\x1b[27;2;27~", "\x1b[27;2u"},
		{"Ctrl+Escape, Num Lock", []string{"\x1b[27;133u"}, "\x1b", "\x1b", "\x1b[27;5;27~", "\x1b[27;133u"},
		{"Alt+Shift+Escape", []string{"\x1b[27;4u"}, "\x1b\x1b", "\x1b\x1b", "\x1b[27;4;27~", "\x1b[27;4u"},
		{"Tab", []string{"\t"}, "\t", "\t", "\t", "\t"},
		{"Shift+Tab", []string{"\x1b[Z", "\x1b[9;2u"}, "\x1b[Z", "\x1b[Z", "\x1b[Z", "\x1b[9;2u"},
		{"Ctrl+Tab", []string{"\x1b[9;5u", "\x1b[27;5;9~"}, "\t", "\x1b[27;5;9~", "\x1b[27;5;9~", "\x1b[9;5u"},
		{"Ctrl+Tab, Num Lock", []string{"\x1b[9;133u"}, "\t", "\x1b[27;5;9~", "\x1b[27;5;9~", "\x1b[9;133u"},
		{"Ctrl+Shift+Tab", []string{"\x1b[9;6u"}, "\x1b[Z", "\x1b[Z", "\x1b[27;6;9~", "\x1b[9;6u"},
		{"Ctrl+Alt+Tab", []string{"\x1b[9;7u"}, "\x1b\t", "\x1b\t", "\x1b[27;7;9~", "\x1b[9;7u"},
		{"Shift+Enter", []string{"\x1b[13;2u"}, "\r", "\x1b[27;2;13~", "\x1b[27;2;13~", "\x1b[13;2u"},
		{"Alt+Shift+Space", []string{"\x1b[32;4u"}, "\x1b ", "\x1b ", "\x1b[27;4;32~", "\x1b[32;4u"},
		{"Ctrl+Left, Num Lock", []string{"\x1b[1;133D"}, "\x1b[1;5D", "\x1b[1;5D", "\x1b[1;5D", "\x1b[1;133D"},
		{"Ctrl+Shift+b", []string{"\x1b[98;6u"}, "\x02", "\x02", "\x1b[27;6;98~", "\x1b[98;6u"},
		{"Alt+b, once and repeated", []string{"\x1bb", "\x1b[98;3u", "\x1b[98;3:2u"}, "\x1bb", "\x1bb", "\x1b[27;3;98~", "\x1b[98;3u"},
		{"Alt+Shift+b", []string{"\x1bB", "\x1b[98;4u", "\x1b[98:66;4u"}, "\x1bB", "\x1bB", "\x1b[27;4;98~", "\x1b[98;4u"},
		{"Alt+Shift+b, modifyOtherKeys", []string{"\x1b[27;4;66~"}, "\x1bB", "\x1bB", "\x1b[27;4;66~", "\x1b[98;4u"},
		{"Alt+Shift+é", []string{"\x1b[233;4u"}, "\x1bÉ", "\x1bÉ", "\x1b[27;4;233~", "\x1b[233;4u"},
		{"Alt+>", []string{"\x1b>"}, "\x1b>", "\x1b>", "\x1b[27;3;62~", "\x1b[62;3u"},
		{"Alt+Shift+., shifted character unknown", []string{"\x1b[46;4u"}, "", "", "\x1b[27;4;46~", "\x1b[46;4u"},
		{"Super+b", []string{"\x1b[98;9u"}, "", "", "", "\x1b[98;9u"},
		{"composed text", []string{"é你👍🏽"}, "é你👍🏽", "é你👍🏽", "é你👍🏽", "é你👍🏽"},
	} {
		for on, want := range map[string]string{"": tt.legacy, "\x1b[>4;1m": tt.level1, "\x1b[>4;2m": tt.level2, "\x1b[>1u": tt.kitty} {
			m := setupReadyModel()
			_, p := openPrinter(t, &m)
			p.print(on)
			for _, host := range tt.host {
				if got := p.typed(t, &m, host); got != want {
					t.Errorf("%s: host sends %q, a program that asked for %q receives %q, want %q", tt.name, host, on, got, want)
				}
			}
		}
	}
}
