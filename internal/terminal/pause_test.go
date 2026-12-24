package terminal

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/icex/termdesk/internal/handover"
	"golang.org/x/sys/unix"
)

func startScript(t *testing.T, script string, cols, rows int) (tr *Terminal, dir string) {
	t.Helper()
	dir = t.TempDir()
	tr, err := New("/bin/sh", []string{"-c", script}, cols, rows, 8, 16, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tr.Close() })
	return tr, dir
}

func (t *Terminal) shows(text string) func() bool {
	return func() bool { return strings.Contains(t.CaptureBufferText(), text) }
}

func pause(t *testing.T, tr *Terminal) {
	t.Helper()
	if err := tr.Pause(10 * time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestPauseLosesNothing(t *testing.T) {
	const lines, rows = 200000, 5
	tr, _ := startScript(t, fmt.Sprintf("seq 1 %d; printf end; read x", lines), 20, rows)
	tr.scrollCap = lines
	go readUntilEnd(tr)
	for i := range 20 {
		time.Sleep(time.Duration(i) * time.Millisecond)
		pause(t, tr)
		before := tr.LinesScrolled()
		time.Sleep(3 * time.Millisecond)
		if after := tr.LinesScrolled(); after != before {
			t.Fatalf("%d more lines while paused", after-before)
		}
		tr.Resume()
	}
	waitFor(t, "the end", tr.shows("end"))
	if n := tr.ScrollbackLen(); n != lines-rows+1 {
		t.Errorf("%d lines saved, want %d", n, lines-rows+1)
	}
	for i := range tr.scrollLen {
		if got := strings.TrimSpace(tr.scrollRing[i].text); got != strconv.Itoa(i+1) {
			t.Fatalf("line %d is %q", i+1, got)
		}
	}
}

// Input that the program does not read must not hold up a pause, and reaches the
// program afterwards.
func TestPauseKeepsInput(t *testing.T) {
	const pieces, size = 100, 3000
	tr, dir := startScript(t, fmt.Sprintf(
		"stty raw -echo; printf ready; until [ -e go ]; do sleep 0.01; done; head -c %d > got; printf done", pieces*size), 20, 5)
	go readUntilEnd(tr)
	waitFor(t, "the program", tr.shows("ready"))
	var want strings.Builder
	for i := range pieces {
		piece := fmt.Sprintf("%0*d", size, i)
		want.WriteString(piece)
		tr.WriteInput([]byte(piece))
	}

	pause(t, tr)
	s := captured(t, tr)
	if len(s.Input) == 0 || !strings.HasSuffix(want.String(), string(s.Input)) {
		t.Errorf("%d bytes of input are kept, want the end of all %d", len(s.Input), want.Len())
	}
	tr.Resume()
	if err := os.WriteFile(filepath.Join(dir, "go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the program to read", tr.shows("done"))
	if got, _ := os.ReadFile(filepath.Join(dir, "got")); string(got) != want.String() {
		t.Errorf("the program got %d bytes that are not what was typed", len(got))
	}
}

// Replies and keys go through a pipe and a queue on their way to the program.
func TestPauseWaitsForInput(t *testing.T) {
	for _, place := range []string{"pipe", "queue"} {
		t.Run(place, func(t *testing.T) {
			p := &scriptedPty{open: true}
			tr := newScriptedTerminal(t, p, 20, 5)
			hold := map[string]*sync.Mutex{"pipe": &tr.mu, "queue": &p.mu}[place]
			hold.Lock()
			tr.emu.Write([]byte("\x1b[5n"))
			paused := make(chan error, 1)
			go func() { paused <- tr.Pause(10 * time.Second) }()
			time.Sleep(50 * time.Millisecond)
			select {
			case err := <-paused:
				paused <- err
				t.Error("paused while a reply is on its way")
			default:
			}
			hold.Unlock()
			if err := <-paused; err != nil {
				t.Fatal(err)
			}
			if p.mu.Lock(); string(p.typed) != "\x1b[0n" {
				t.Errorf("the program got %q", p.typed)
			}
			p.mu.Unlock()
		})
	}
}

// Input that found no room in the queue is not waited for.
func TestPauseAfterTooMuchInput(t *testing.T) {
	tr, _ := startScript(t, "stty raw -echo; printf ready; exec sleep 100", 20, 5)
	go readUntilEnd(tr)
	waitFor(t, "the program", tr.shows("ready"))
	for range 1000 {
		tr.WriteInput(make([]byte, 100))
	}
	pause(t, tr)
	tr.Resume()
}

func TestPauseTimesOut(t *testing.T) {
	for name, output := range map[string]string{
		"processing": `printf '\a'`,
		"queue full": `printf '\a'; seq 1 100000`,
	} {
		t.Run(name, func(t *testing.T) {
			tr, _ := startScript(t, output+`; while read x; do echo "got $x"; done`, 20, 5)
			busy, release := make(chan struct{}), make(chan struct{})
			tr.SetOnBell(func() { close(busy); <-release })
			go readUntilEnd(tr)
			<-busy
			time.Sleep(50 * time.Millisecond) // the reader goes on until the queue is full
			if err := tr.Pause(50 * time.Millisecond); err == nil {
				t.Error("paused while output is being processed")
			}
			close(release)
			tr.SendText("text\r")
			waitFor(t, "the program to go on", tr.shows("got text"))
			pause(t, tr)
			tr.Resume()
		})
	}
}

func TestPauseAfterTheEnd(t *testing.T) {
	tr, _ := startScript(t, "printf bye", 20, 5)
	readUntilEnd(tr)
	pause(t, tr)
	if s := captured(t, tr); s.Emulator.Main.Cells[0].Text != "b" {
		t.Error("the last screen is not kept")
	}
	tr.Resume()
}

func TestCloseWhilePaused(t *testing.T) {
	tr, _ := startScript(t, "read x", 20, 5)
	ended := make(chan struct{})
	go func() { defer close(ended); readUntilEnd(tr) }()
	pause(t, tr)
	tr.Close()
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Error("the reader waits forever")
	}
}

// handedOver returns the state of a terminal and lets go of the descriptor, as
// an exec does.
func handedOver(t *testing.T, tr *Terminal) handover.Terminal {
	t.Helper()
	pause(t, tr)
	s := captured(t, tr)
	fd, err := unix.FcntlInt(uintptr(s.Fd), unix.F_DUPFD_CLOEXEC, 3)
	if err != nil {
		t.Fatal(err)
	}
	if err := tr.pty.(*PtySession).file.Close(); err != nil {
		t.Fatal(err)
	}
	s.Fd = fd
	return s
}

func adopt(t *testing.T, s handover.Terminal) *Terminal {
	t.Helper()
	tr, err := Adopt(s, 8, 16)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tr.Close() })
	go readUntilEnd(tr)
	return tr
}

func TestAdopt(t *testing.T) {
	first, _ := startScript(t, `while read x; do echo "got $x"; done`, 20, 6)
	go readUntilEnd(first)
	first.SendText("one\r")
	waitFor(t, "the program", first.shows("got one"))

	s := handedOver(t, first)
	s.Input = []byte("two\r")
	second := adopt(t, s)
	waitFor(t, "input that was left", second.shows("got two"))
	second.SendText("three\r")
	waitFor(t, "more input", second.shows("got three"))
	if want := "one\ngot one\ntwo\ngot two\nthree\ngot three"; !strings.HasPrefix(second.CaptureFullBuffer(100), want) {
		t.Errorf("the terminal shows %q, want %q", second.CaptureFullBuffer(100), want)
	}
	second.Resize(30, 7)
	if ws, err := unix.IoctlGetWinsize(int(second.pty.Fd()), unix.TIOCGWINSZ); err != nil || *ws != (unix.Winsize{Row: 7, Col: 30, Xpixel: 240, Ypixel: 112}) {
		t.Errorf("the size is %+v (%v)", ws, err)
	}
	pause(t, second) // works again
	second.Resume()

	second.Close()
	if err := syscall.Kill(s.Pid, 0); err != syscall.ESRCH {
		t.Errorf("the program is still there: %v", err)
	}
}

// A state that cannot be restored must not cost the program.
func TestAdoptWithDamagedState(t *testing.T) {
	for name, damage := range map[string]func(*handover.Terminal){
		"cells": func(s *handover.Terminal) { s.Emulator.Main.Cells = nil },
		"size":  func(s *handover.Terminal) { s.Cols = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			first, _ := startScript(t, `trap 'echo again' WINCH; printf ready; while :; do sleep 0.01; done`, 20, 6)
			go readUntilEnd(first)
			waitFor(t, "the program", first.shows("ready"))
			s := handedOver(t, first)
			damage(&s)
			second := adopt(t, s)
			waitFor(t, "the program to draw again", second.shows("again"))
		})
	}
}

func TestAdoptRejectsOtherFiles(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "file"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	good := handover.Terminal{Fd: int(f.Fd()), Cols: 20, Rows: 5}
	for _, fd := range []int{good.Fd, -1, 1 << 20} {
		s := good
		s.Fd = fd
		if tr, err := Adopt(s, 0, 0); err == nil {
			tr.Close()
			t.Errorf("descriptor %d is no terminal", fd)
		}
	}
	if _, err := f.WriteString("still open"); err != nil {
		t.Error(err)
	}
}
