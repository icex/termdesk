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

	"github.com/icex/termdesk/internal/terminal"
	"github.com/icex/termdesk/internal/window"
	"github.com/icex/termdesk/pkg/geometry"
)

// printer is a terminal device whose program prints what a test tells it to.
type printer struct {
	output bytes.Buffer
	term   *terminal.Terminal
}

func (p *printer) Read(b []byte) (int, error)     { return p.output.Read(b) }
func (p *printer) Write(b []byte) (int, error)    { return len(b), nil }
func (p *printer) Resize(rows, cols uint16) error { return nil }
func (p *printer) Close() error                   { return nil }
func (p *printer) Signal(os.Signal) error         { return nil }
func (p *printer) Pid() int                       { return 0 }
func (p *printer) Fd() uintptr                    { return 0 }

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
	p := &printer{}
	p.term = terminal.NewWithDeps(p, cvt.NewSafeEmulator(cr.Width, cr.Height), cr.Width, cr.Height)
	t.Cleanup(func() { p.term.Close() })
	m.terminals[w.ID] = p.term
	m.inputMode = ModeTerminal
	return w, p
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
