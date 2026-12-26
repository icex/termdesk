package app

import (
	"io"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

// slowModel needs as long for a frame as a phone does, or a desktop with many windows.
type slowModel struct{ hostedModel }

func (s slowModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := s.hostedModel.Update(msg)
	return slowModel{next.(hostedModel)}, cmd
}

func (s slowModel) View() tea.View {
	time.Sleep(40 * time.Millisecond)
	return s.hostedModel.View()
}

// Programs can print faster than the app draws. The user must not have to wait until it
// has drawn all of that.
func TestOutputDoesNotDelayInput(t *testing.T) {
	for name, script := range map[string]string{
		"output": `while :; do echo text; sleep 0.004; done`,
		"bells":  `while :; do printf '\a'; sleep 0.004; done`,
		"images": `while :; do printf '\033_Ga=t,i=1,f=24,s=1,v=1,m=0;AAAA\033\\'; sleep 0.004; done`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("TERMDESK_GRAPHICS", "kitty")
			m := setupDesktop(t)
			p := tea.NewProgram(slowModel{hostedModel{m}}, tea.WithInput(nil), tea.WithOutput(io.Discard),
				tea.WithWindowSize(120, 40), tea.WithoutSignals())
			m.SetProgram(p)
			done := make(chan struct{})
			go func() { defer close(done); p.Run() }()
			defer func() {
				p.Kill()
				<-done
				m.closeAllTerminals()
			}()
			opened := make(chan struct{})
			p.Send(updateFunc(func(m *Model) tea.Cmd {
				defer close(opened)
				for range 3 {
					m.openTerminalWindowWith("/bin/sh", []string{"-c", script}, "", "")
				}
				return nil
			}))
			<-opened
			time.Sleep(time.Second)

			start, handled := time.Now(), make(chan struct{})
			go p.Send(updateFunc(func(m *Model) tea.Cmd { close(handled); return nil }))
			select {
			case <-handled:
				t.Logf("the user waits %v", time.Since(start))
			case <-time.After(time.Second):
				t.Error("the user still waits after a second")
			}
			buf := make([]byte, 1<<20)
			if n := strings.Count(string(buf[:runtime.Stack(buf, true)]), "app.safeSend("); n > 3 {
				t.Errorf("%d messages are waiting", n)
			}
		})
	}
}

// newsModel notes what comes.
type newsModel struct{ got chan terminalNewsMsg }

func (m newsModel) Init() tea.Cmd  { return nil }
func (m newsModel) View() tea.View { return tea.View{} }
func (m newsModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if news, ok := msg.(terminalNewsMsg); ok {
		m.got <- news
	}
	return m, nil
}

func TestTerminalNews(t *testing.T) {
	m := newsModel{make(chan terminalNewsMsg, 1000)}
	p := tea.NewProgram(m, tea.WithInput(nil), tea.WithOutput(io.Discard), tea.WithoutSignals())
	done := make(chan struct{})
	go func() { defer close(done); p.Run() }()
	defer func() { p.Kill(); <-done }()

	var news terminalNews
	want := []tea.Msg{PtyOutputMsg{WindowID: "a"}, BellMsg{WindowID: "a"}, PtyOutputMsg{WindowID: "b"}, ImagesChangedMsg{}}
	for round := range 2 {
		time.Sleep(100 * time.Millisecond) // it begins again after a pause
		start := time.Now()
		for time.Since(start) < 200*time.Millisecond {
			for _, msg := range want {
				news.add(p, msg)
			}
		}
		last := BellMsg{WindowID: "last"}
		news.add(p, last)
		seen := map[tea.Msg]bool{}
		messages := 0
		for !seen[last] {
			select {
			case msgs := <-m.got:
				messages++
				for i, msg := range msgs {
					if slices.Contains(msgs[:i], msg) {
						t.Fatalf("round %d: twice in a message: %v", round, msgs)
					}
					seen[msg] = true
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("round %d: the last one is missing, got %v", round, seen)
			}
		}
		if most := int(time.Since(start)/(16*time.Millisecond)) + 2; messages > most {
			t.Errorf("round %d: %d messages in %v", round, messages, time.Since(start))
		}
		for _, msg := range want {
			if !seen[msg] {
				t.Errorf("round %d: %v is missing", round, msg)
			}
		}
	}
}
