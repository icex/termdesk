package terminal

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/cvt"
)

// scriptedPty is a program that prints the given chunks and then exits, or
// keeps running if open is set. It records what is typed.
type scriptedPty struct {
	chunks []string
	open   bool

	mu    sync.Mutex
	typed []byte
	stop  chan struct{}
	once  sync.Once
}

func newScriptedTerminal(t testing.TB, p *scriptedPty, cols, rows int) *Terminal {
	t.Helper()
	p.stop = make(chan struct{})
	tr := NewWithDeps(p, cvt.NewSafeEmulator(cols, rows), cols, rows)
	t.Cleanup(func() { tr.Close() })
	return tr
}

func (p *scriptedPty) Read(buf []byte) (int, error) {
	if len(p.chunks) > 0 {
		n := copy(buf, p.chunks[0])
		p.chunks = p.chunks[1:]
		return n, nil
	}
	if p.open {
		<-p.stop
	}
	return 0, io.EOF
}

func (p *scriptedPty) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.typed = append(p.typed, b...)
	return len(b), nil
}

func (p *scriptedPty) Resize(rows, cols uint16) error { return nil }
func (p *scriptedPty) Close() error                   { p.once.Do(func() { close(p.stop) }); return nil }
func (p *scriptedPty) Signal(os.Signal) error         { return nil }
func (p *scriptedPty) Pid() int                       { return 0 }
func (p *scriptedPty) Fd() uintptr                    { return 0 }

// readUntilEnd is the loop the app runs for every terminal.
func readUntilEnd(tr *Terminal) {
	buf := make([]byte, 32768)
	for {
		if _, err := tr.ReadOnce(buf); err != nil {
			return
		}
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func burst(lines int, last string) []string {
	chunks := make([]string, 0, lines+1)
	for i := range lines {
		chunks = append(chunks, fmt.Sprintf("line %d\r\n", i))
	}
	return append(chunks, last)
}

func TestPromptAfterBurstIsShown(t *testing.T) {
	tr := newScriptedTerminal(t, &scriptedPty{chunks: burst(3000, "PROMPT> "), open: true}, 40, 10)
	// Hold the emulator back so that output piles up.
	busy := make(chan struct{})
	tr.SetOnOutput(func() { <-busy })
	go readUntilEnd(tr)
	time.Sleep(50 * time.Millisecond)
	close(busy)
	waitFor(t, "the prompt", func() bool {
		return strings.Contains(tr.CaptureFullBuffer(10), "line 2999\nPROMPT>")
	})
	if n := tr.ScrollbackLen(); n != 3001-10 {
		t.Errorf("history has %d lines, want %d", n, 3001-10)
	}
}

func TestReadEndsAfterLastOutputIsOnScreen(t *testing.T) {
	tr := newScriptedTerminal(t, &scriptedPty{chunks: burst(3000, "BUILD FAILED")}, 40, 10)
	busy := make(chan struct{})
	tr.SetOnOutput(func() { <-busy })
	time.AfterFunc(50*time.Millisecond, func() { close(busy) })
	readUntilEnd(tr)
	if got := tr.CaptureFullBuffer(10); !strings.HasSuffix(got, "BUILD FAILED") {
		t.Fatalf("last output missing when the end was reported: %q", got)
	}
	if _, err := tr.ReadOnce(make([]byte, 16)); err == nil {
		t.Error("reading past the end reported no error")
	}
}

func TestPromptReturnsAfterInterruptingFlood(t *testing.T) {
	tr, err := New("/bin/bash", []string{"--norc", "--noprofile", "-i"}, 120, 40, 0, 0, "")
	if err != nil {
		t.Skip("bash not available")
	}
	defer tr.Close()
	go readUntilEnd(tr)
	tr.WriteInput([]byte("PS1='PROMPT> '; yes flooding the terminal\r"))
	waitFor(t, "the flood", func() bool { return tr.ScrollbackLen() > 5000 })
	time.Sleep(300 * time.Millisecond)
	tr.WriteInput([]byte{3})
	waitFor(t, "the prompt", func() bool { return strings.HasSuffix(tr.CaptureFullBuffer(40), "\nPROMPT>") })
}

func TestCloseWhileProgramFloods(t *testing.T) {
	tr, err := New("/bin/sh", []string{"-c", "exec yes"}, 80, 24, 0, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { readUntilEnd(tr); close(ended) }()
	waitFor(t, "the flood", func() bool { return tr.ScrollbackLen() > 5000 })
	go tr.Close()
	select {
	case <-ended:
	case <-time.After(20 * time.Second):
		t.Fatal("the reader is stuck after Close")
	}
	<-tr.emuWriteDone
}
