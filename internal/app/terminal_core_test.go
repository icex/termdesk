package app

import (
	"io"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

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
		u, _ := m.Update(msg)
		m = u.(Model)
	case <-time.After(60 * time.Second):
		t.Fatal("the end of the program was not reported")
	}
	content := m.View().Content
	if !strings.Contains(content, "[exited]") || !strings.Contains(content, "BUILD FAILED") {
		t.Errorf("exited window does not show the last output: %v", m.terminals[m.wm.FocusedWindow().ID].CaptureBufferText())
	}
}
