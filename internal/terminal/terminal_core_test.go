package terminal

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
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

func (p *scriptedPty) input() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return string(p.typed)
}

func (p *scriptedPty) Resize(rows, cols uint16) error { return nil }
func (p *scriptedPty) Close() error                   { p.once.Do(func() { close(p.stop) }); return nil }
func (p *scriptedPty) Signal(os.Signal) error         { return nil }
func (p *scriptedPty) Pid() int                       { return 0 }
func (p *scriptedPty) Fd() uintptr                    { return 0 }
func (p *scriptedPty) SetDeadline(time.Time) error    { return nil }

// readUntilEnd is the loop the app runs for every terminal.
func readUntilEnd(tr *Terminal) error {
	buf := make([]byte, 32768)
	for {
		if _, err := tr.ReadOnce(buf); err != nil {
			return err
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

func fileExists(name string) bool {
	_, err := os.Stat(name)
	return err == nil
}

// A silent process that ignores the hangup must not keep the terminal open.
func TestCloseReleasesTerminalUsedInBackground(t *testing.T) {
	noticed := filepath.Join(t.TempDir(), "noticed")
	tr, err := New("/bin/sh", []string{"-c", `
		exec 3<&0
		(trap "" HUP; read line <&3; : > "$NOTICED") &
		echo started
		exec sleep 60`}, 80, 24, 0, 0, "", "NOTICED="+noticed)
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- readUntilEnd(tr) }()
	waitFor(t, "output", func() bool { return strings.Contains(tr.CaptureBufferText(), "started") })
	tr.Resize(100, 30)
	tr.Close()
	waitFor(t, "the background process to notice that the terminal is gone", func() bool { return fileExists(noticed) })
	select {
	case err := <-ended:
		if err != io.EOF { // the app warns about anything unusual
			t.Errorf("reading a closed terminal reported %v, want EOF", err)
		}
	case <-time.After(20 * time.Second):
		t.Error("the reader is still blocked after Close")
	}
}

func TestCloseHangsUpBackgroundJobs(t *testing.T) {
	hangup := filepath.Join(t.TempDir(), "hangup")
	tr, err := New("/bin/bash", []string{"--norc", "--noprofile", "-i"}, 80, 24, 0, 0, "", "HANGUP="+hangup)
	if err != nil {
		t.Skip("bash not available")
	}
	go readUntilEnd(tr)
	tr.WriteInput([]byte("(trap ': > \"$HANGUP\"; exit' HUP; echo job $((6*7)) runs; while :; do sleep 0.05; done) &\r"))
	waitFor(t, "the background job", func() bool { return strings.Contains(tr.CaptureBufferText(), "job 42 runs") })
	tr.Close()
	waitFor(t, "the background job to be hung up", func() bool { return fileExists(hangup) })
}

// Whoever closes a window to cancel "sleep 3600; shutdown" does not want the shutdown now.
func TestCloseDoesNotRunTheNextCommand(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	tr, err := New("/bin/sh", []string{"-i"}, 80, 24, 0, 0, "", "RAN="+ran)
	if err != nil {
		t.Fatal(err)
	}
	go readUntilEnd(tr)
	tr.WriteInput([]byte("echo job $((6*7)) runs; sleep 1000; : > \"$RAN\"\r"))
	waitFor(t, "the first command", func() bool { return strings.Contains(tr.CaptureBufferText(), "job 42 runs") })
	time.Sleep(50 * time.Millisecond) // until sleep runs
	tr.Close()
	time.Sleep(100 * time.Millisecond)
	if fileExists(ran) {
		t.Error("closing the terminal has started the next command")
	}
}

// A shell that sees the end of its input before the hangup exits as usual, and leaves its
// background jobs running. So the terminal has to last until the program is done with the
// hangup.
func TestTerminalLastsUntilHangupIsHandled(t *testing.T) {
	handled := filepath.Join(t.TempDir(), "handled")
	p, err := NewPtySession("/bin/sh", []string{"-c", `
		trap '[ -t 0 ] && : > "$HANDLED"; exit' HUP
		echo started
		while :; do sleep 0.01; done`}, 24, 80, 0, 0, "", "HANDLED="+handled)
	if err != nil {
		t.Fatal(err)
	}
	if output, err := bufio.NewReader(p).ReadString('\n'); err != nil {
		t.Fatalf("got %q, %v", output, err)
	}
	p.Close()
	if !fileExists(handled) {
		t.Error("the terminal was gone before the program could handle the hangup")
	}
}

// endingPty is a program that asks the terminal something at its end, and waits for the
// answer. Neovim does that.
type endingPty struct {
	scriptedPty
	question chan string
	answered bool
}

func (p *endingPty) Read(buf []byte) (int, error) {
	select {
	case s := <-p.question:
		return copy(buf, s), nil
	case <-p.stop:
		return 0, io.EOF
	}
}

func (p *endingPty) Close() error {
	p.question <- "\x1b[c"
	for end := time.Now().Add(5 * time.Second); !p.answered && time.Now().Before(end); time.Sleep(time.Millisecond) {
		p.answered = strings.HasSuffix(p.input(), "c")
	}
	return p.scriptedPty.Close()
}

// The user waits until the program has ended.
func TestCloseAnswersTheProgram(t *testing.T) {
	p := &endingPty{scriptedPty: scriptedPty{stop: make(chan struct{})}, question: make(chan string)}
	tr := NewWithDeps(p, cvt.NewSafeEmulator(80, 24), 80, 24)
	ended := make(chan error, 1)
	go func() { ended <- readUntilEnd(tr) }()
	tr.SetOnOutput(func() { t.Error("the app hears of output of a closed terminal") })
	tr.Close()
	if !p.answered {
		t.Error("the program has asked in vain")
	}
	if err := <-ended; err != io.EOF {
		t.Errorf("reading a closed terminal reported %v, want EOF", err)
	}
}

func TestCloseEndsProgramThatIgnoresHangup(t *testing.T) {
	tr, err := New("/bin/sh", []string{"-c", `trap "" HUP; echo started; while :; do sleep 0.05; done`}, 80, 24, 0, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	go readUntilEnd(tr)
	waitFor(t, "output", func() bool { return strings.Contains(tr.CaptureBufferText(), "started") })
	pid := tr.Pid()
	tr.Close()
	if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
		t.Errorf("the program still exists after Close: %v", err)
	}
}

func TestLargePasteReachesSlowProgram(t *testing.T) {
	tr, err := New("/bin/sh", []string{"-c", `stty raw -echo; echo started; sleep 0.2; head -c 500000 | cksum; exec sleep 60`}, 80, 24, 0, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()
	go readUntilEnd(tr)
	waitFor(t, "output", func() bool { return strings.Contains(tr.CaptureBufferText(), "started") })
	paste := strings.Repeat("0123456789abcdefghijklmnopqrstuvwxyz.ABCDEFGHIJKL\n", 10000)
	cmd := exec.Command("cksum")
	cmd.Stdin = strings.NewReader(paste)
	want, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	tr.Paste(paste)
	waitFor(t, "the checksum "+string(want), func() bool {
		return strings.Contains(tr.CaptureBufferText(), strings.TrimSpace(string(want)))
	})
}

func TestPasteStaysBehindKeys(t *testing.T) {
	p := &scriptedPty{open: true}
	tr := newScriptedTerminal(t, p, 20, 5)
	for range 100 {
		tr.SendKey('k', 0, "k")
		tr.Paste("paste")
	}
	want := strings.Repeat("kpaste", 100)
	waitFor(t, "the input", func() bool { return len(p.input()) >= len(want) })
	if got := p.input(); got != want {
		t.Errorf("the program gets %.60q…, want %.60q…", got, want)
	}
}

func TestStateAfterResets(t *testing.T) {
	type state struct{ cursorHidden, mouse, paste, alt, sync bool }
	const on = "\x1b[?25l\x1b[?1002h\x1b[?2004h\x1b[?2026h"
	const alt, leaveAlt = "\x1b[?1049h", "\x1b[?1049l"
	for _, tt := range []struct {
		name, in string
		want     state
	}{
		{"everything on", alt + on, state{true, true, true, true, true}},
		{"full reset", on + "\x1bc", state{}},
		{"full reset of the alternate screen", alt + on + "\x1bc", state{}},
		{"soft reset", alt + on + "\x1b[!p", state{false, true, true, true, true}},
		{"cursor hidden on the alternate screen only", alt + on + leaveAlt, state{false, true, true, false, true}},
		{"cursor hidden before the alternate screen", on + alt + leaveAlt, state{true, true, true, false, true}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tr := newScriptedTerminal(t, &scriptedPty{open: true}, 20, 5)
			tr.safeEmuWrite([]byte(tt.in))
			tr.mu.Lock()
			got := state{tr.cursorHidden, tr.mouseMode != 0, tr.bracketedPaste, tr.altScreen, tr.syncOutput}
			tr.mu.Unlock()
			if got != tt.want {
				t.Errorf("state is %+v, want %+v", got, tt.want)
			}
			if emu := tr.emu.(*scrollEmulator); got.cursorHidden != emu.CursorHidden() || got.alt != emu.IsAltScreen() {
				t.Errorf("state is %+v, but the emulator disagrees", got)
			}
		})
	}
}
