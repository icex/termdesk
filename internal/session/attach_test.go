package session

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/charmbracelet/x/term"
	"github.com/creack/pty"
	"golang.org/x/sys/unix"

	"github.com/icex/termdesk/internal/ttyprobe"
)

// attachClient is a client process on a terminal of its own.
type attachClient struct {
	cmd       *exec.Cmd
	ptmx, tty *os.File
	before    *term.State
	exited    chan struct{}

	mu  sync.Mutex
	out bytes.Buffer
}

// The question of the client for mode 2026, and the answer of a terminal that knows it.
const (
	syncQuestion = "\x1b[?2026$p"
	syncAnswer   = "\x1b[?2026;2$y"
)

// startAttach starts a client. When it asks its terminal for mode 2026, the terminal
// sends whenAsked, piece by piece. For an empty piece it pauses until the client has
// given up.
func startAttach(t *testing.T, name string, whenAsked ...string) *attachClient {
	t.Helper()
	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	c := &attachClient{ptmx: ptmx, tty: tty, exited: make(chan struct{})}
	if c.before, err = term.GetState(tty.Fd()); err != nil {
		t.Fatalf("GetState: %v", err)
	}
	c.cmd = exec.Command(os.Args[0], "--attach", name)
	c.cmd.Stdin, c.cmd.Stdout, c.cmd.Stderr = tty, tty, tty
	c.cmd.Env = append(os.Environ(), "GORACE=atexit_sleep_ms=0")
	c.cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := c.cmd.Start(); err != nil {
		t.Fatalf("start client: %v", err)
	}
	go func() {
		c.cmd.Wait()
		close(c.exited)
	}()
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := ptmx.Read(buf)
			c.mu.Lock()
			c.out.Write(buf[:n])
			c.mu.Unlock()
			if bytes.Contains(buf[:n], []byte(syncQuestion)) {
				for _, piece := range whenAsked {
					if piece == "" {
						time.Sleep(200 * time.Millisecond)
					}
					ptmx.WriteString(piece)
				}
			}
			if err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		c.cmd.Process.Kill()
		<-c.exited
		tty.Close()
		ptmx.Close()
	})
	return c
}

func (c *attachClient) output() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.out.String()
}

// waitExit checks that the client ends without an error, has given back the
// terminal as it was, and says want.
func (c *attachClient) waitExit(t *testing.T, want string) {
	t.Helper()
	select {
	case <-c.exited:
	case <-time.After(20 * time.Second):
		t.Fatalf("client still running, output %q", c.output())
	}
	for end := time.Now().Add(5 * time.Second); !strings.Contains(c.output(), want); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Errorf("client did not say %q: %q", want, c.output())
			break
		}
	}
	if code := c.cmd.ProcessState.ExitCode(); code != 0 {
		t.Errorf("exit code %d (%v), output %q", code, c.cmd.ProcessState, c.output())
	}
	if !strings.Contains(c.output(), "\x1b[?1049l") {
		t.Errorf("client did not leave the alt screen: %q", c.output())
	}
	if after, err := term.GetState(c.tty.Fd()); err != nil || !reflect.DeepEqual(after, c.before) {
		t.Errorf("terminal settings not restored: %+v, %v, want %+v", after, err, c.before)
	}
}

// listenAs makes the test the server of a session, as far as clients can tell.
func listenAs(t *testing.T, name string) *net.UnixListener {
	t.Helper()
	t.Setenv("XDG_RUNTIME_DIR", shortTempDir(t))
	writeSessionFiles(t, name, serverProcess(t, name))
	os.Remove(SocketPath(name))
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: SocketPath(name), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln
}

// acceptTyping accepts a client and waits until a key it typed has arrived.
func acceptTyping(t *testing.T, ln *net.UnixListener, c *attachClient) net.Conn {
	t.Helper()
	ln.SetDeadline(time.Now().Add(20 * time.Second))
	conn, err := ln.Accept()
	if err != nil {
		t.Fatalf("client did not connect: %v, output %q", err, c.output())
	}
	t.Cleanup(func() { conn.Close() })
	WriteMsg(conn, MsgRedraw, []byte("\x1b[?1049hdesktop"))
	for !strings.Contains(c.output(), "desktop") {
		time.Sleep(5 * time.Millisecond)
	}
	c.ptmx.Write([]byte("k"))
	conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	for {
		typ, _, err := ReadMsg(conn)
		if err != nil {
			t.Fatalf("no input from client: %v", err)
		}
		if typ == MsgInput {
			return conn
		}
	}
}

// The terminal can get another size while the client still waits for its answers.
func TestResizeDuringAttachArrives(t *testing.T) {
	ln := listenAs(t, "work")
	c := startAttach(t, "work")
	ln.SetDeadline(time.Now().Add(20 * time.Second))
	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	c.waitFor(t, syncQuestion)
	pty.Setsize(c.ptmx, &pty.Winsize{Rows: 33, Cols: 99})
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		typ, payload, err := ReadMsg(conn)
		if err != nil {
			t.Fatalf("the server does not get the new size: %v", err)
		}
		if typ == MsgResize {
			if rows, cols := DecodeResize(payload); rows == 33 && cols == 99 {
				return
			}
		}
	}
}

// readInput returns what a client sends as input until it ends with last.
func readInput(t *testing.T, conn net.Conn, last string) string {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	var input []byte
	for !bytes.HasSuffix(input, []byte(last)) {
		typ, payload, err := ReadMsg(conn)
		if err != nil {
			t.Fatalf("no %q: %v after %.200q", last, err, input)
		}
		if typ == MsgInput {
			input = append(input, payload...)
		}
	}
	return string(input)
}

// The client asks the terminal whether it knows mode 2026. What the user types before
// that and in the meantime is meant for the session, whatever it looks like.
func TestTypingDuringAttachArrives(t *testing.T) {
	for name, tt := range map[string]struct {
		whenAsked []string
		typed     string
		sync      bool
	}{
		"answered at once":      {[]string{syncAnswer}, "", true},
		"typed before":          {[]string{"ls\r" + syncAnswer}, "ls\r", true},
		"typed after":           {[]string{syncAnswer + "ls\r"}, "ls\r", true},
		"typed in between":      {[]string{"l", "s", syncAnswer, "\r"}, "ls\r", true},
		"no answer":             {[]string{"l", "s\r"}, "ls\r", false},
		"mode not known":        {[]string{"l", "\x1b[?2026;0$y", "s\r"}, "ls\r", false},
		"looks like the answer": {[]string{"2026 ;0$y ", syncAnswer, "$y"}, "2026 ;0$y $y", true},
		"report of other mode":  {[]string{"\x1b[?2004;0$y", syncAnswer}, "\x1b[?2004;0$y", true},
		"escape and answer":     {[]string{"\x1b", syncAnswer, "\x1b[A"}, "\x1b\x1b[A", true},
		"late answer":           {[]string{"l", "", "s" + syncAnswer + "\r"}, "ls\r", false},
		"answer in a paste":     {[]string{"\x1b[200~one\r", syncAnswer, "two\x1b[201~"}, "\x1b[200~one\rtwo\x1b[201~", true},
	} {
		t.Run(name, func(t *testing.T) {
			ln := listenAs(t, "work")
			c := startAttach(t, "work", tt.whenAsked...)
			c.ptmx.WriteString("early ")
			ln.SetDeadline(time.Now().Add(20 * time.Second))
			conn, err := ln.Accept()
			if err != nil {
				t.Fatalf("client did not connect: %v, output %q", err, c.output())
			}
			defer conn.Close()
			frame := string(syncStart) + "desktop" + string(syncEnd)
			WriteMsg(conn, MsgOutput, []byte(frame))
			want := "early " + tt.typed
			got := readInput(t, conn, want) // without another key
			c.ptmx.WriteString("late")
			if got += readInput(t, conn, "late"); got != want+"late" {
				t.Errorf("the session gets %q, want %q", got, want+"late")
			}
			for !strings.Contains(c.output(), "desktop") {
				time.Sleep(time.Millisecond)
			}
			if got := strings.Contains(c.output(), frame); got != tt.sync {
				t.Errorf("the terminal gets the marks of a frame: %v, want %v", got, tt.sync)
			}
		})
	}
}

func TestAttachTellsDetachFromEnd(t *testing.T) {
	t.Run("detached", func(t *testing.T) {
		ln := listenAs(t, "work")
		c := startAttach(t, "work")
		acceptTyping(t, ln, c).Close()
		c.waitExit(t, `[detached from session "work", which is still running]`)
	})
	// Moving the mouse sends input all the time, so the client often finds out
	// by failing to send.
	t.Run("detached while typing", func(t *testing.T) {
		ln := listenAs(t, "work")
		for range 5 {
			c := startAttach(t, "work")
			conn := acceptTyping(t, ln, c)
			stop := make(chan struct{})
			go func() {
				for {
					select {
					case <-stop:
						return
					default:
						c.ptmx.Write([]byte("k"))
					}
				}
			}()
			go func() {
				for {
					if _, _, err := ReadMsg(conn); err != nil {
						return
					}
				}
			}()
			time.Sleep(10 * time.Millisecond)
			conn.Close()
			<-c.exited
			close(stop)
			c.waitExit(t, `[detached from session "work", which is still running]`)
		}
	})
	t.Run("ended", func(t *testing.T) {
		ln := listenAs(t, "work")
		c := startAttach(t, "work")
		conn := acceptTyping(t, ln, c)
		ln.Close() // what a server does first when it ends
		conn.Close()
		c.waitExit(t, `[session "work" ended]`)
	})
	// Then its files are still there, and its process until the parent has noticed.
	t.Run("killed", func(t *testing.T) {
		ln := listenAs(t, "work")
		c := startAttach(t, "work")
		conn := acceptTyping(t, ln, c)
		pid := serverPid("work")
		syscall.Kill(pid, syscall.SIGKILL)
		for strings.Contains(processArgs(pid), "work") {
			time.Sleep(time.Millisecond)
		}
		conn.Close()
		c.waitExit(t, `[session "work" ended]`)
	})
}

// detach lets a client detach that still sends what it has read, and returns that.
func (c *attachClient) detach(t *testing.T, conn net.Conn) <-chan string {
	t.Helper()
	sent := make(chan string, 1)
	go func() {
		var input []byte
		for {
			typ, payload, err := ReadMsg(conn)
			if err != nil {
				sent <- string(input)
				return
			}
			if typ == MsgInput {
				input = append(input, payload...)
			}
		}
	}()
	if err := conn.(*net.UnixConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	return sent
}

// unread returns what a client has left in its terminal for the shell.
func (c *attachClient) unread(t *testing.T) string {
	t.Helper()
	<-c.exited
	fd := c.tty.Fd()
	if _, err := term.MakeRaw(fd); err != nil {
		t.Fatal(err)
	}
	var input []byte
	for buf := make([]byte, 4096); ; {
		n, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, 100)
		if err == unix.EINTR {
			continue
		}
		if n == 0 {
			return string(input)
		}
		if n, err = c.tty.Read(buf); err != nil {
			t.Fatal(err)
		}
		input = append(input, buf[:n]...)
	}
}

func TestShellGetsWhatIsTypedAfterDetach(t *testing.T) {
	ln := listenAs(t, "work")
	c := startAttach(t, "work")
	sent := c.detach(t, acceptTyping(t, ln, c))
	var typed string
	for i, exited := 0, false; !exited; i++ {
		key := fmt.Sprint(i, " ")
		c.ptmx.WriteString(key)
		typed += key
		select {
		case <-c.exited:
			exited = true
		case <-time.After(time.Millisecond):
		}
	}
	session, shell := <-sent, c.unread(t)
	if session+shell != typed {
		t.Errorf("typed %q, the session gets %q and the shell %q", typed, session, shell)
	}
}

// The shell would take the lines of a paste for commands.
func TestShellDoesNotGetTheRestOfPaste(t *testing.T) {
	for _, tt := range []struct{ name, begins, one, two, three string }{
		{"paste", "\x1b[200~", "one\r", "two\r", "three\x1b[201~"},
		{"clipboard", "\x1b]52;c;", "b25l", "dHdv", "dGhyZWU=\x1b\\"},
		{"clipboard with BEL", "\x1b]52;c;", "b25l", "dHdv", "dGhyZWU=\a"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ln := listenAs(t, "work")
			c := startAttach(t, "work")
			conn := acceptTyping(t, ln, c)
			c.ptmx.WriteString(tt.begins + tt.one)
			readInput(t, conn, tt.one)
			sent := c.detach(t, conn)
			for range 50 {
				c.ptmx.WriteString(tt.two)
				time.Sleep(time.Millisecond)
			}
			<-sent                  // the client has left the session
			time.Sleep(time.Second) // the connection of the terminal is slow
			c.ptmx.WriteString(tt.three + "ls")
			if got := c.unread(t); got != "ls" {
				t.Errorf("the shell gets %q", got)
			}
		})
	}
}

// stopReading makes the terminal take no more output until c.mu is unlocked, and waits
// until the client is stuck with some. It returns how much that is.
func (c *attachClient) stopReading(conn net.Conn) (bytes int) {
	c.mu.Lock()
	conn.SetWriteDeadline(time.Now().Add(300 * time.Millisecond))
	for WriteMsg(conn, MsgOutput, make([]byte, 1<<15)) == nil {
		bytes += 1 << 15
	}
	return bytes
}

// After a detach nobody sees the last output. A slow terminal would need seconds for it, and
// until then it sends the shell a report whenever the mouse moves.
func TestDetachDropsOutput(t *testing.T) {
	ln := listenAs(t, "work")
	c := startAttach(t, "work", syncAnswer)
	conn := acceptTyping(t, ln, c)
	before, sent := strings.Count(c.output(), "\x00"), c.stopReading(conn)
	conn.Close()
	time.Sleep(50 * time.Millisecond)
	c.mu.Unlock()
	c.waitExit(t, `[detached from session "work", which is still running]`)
	if got := strings.Count(c.output(), "\x00") - before; got > sent/2 {
		t.Errorf("the terminal still gets %d of %d bytes", got, sent)
	}
}

// The client can still be busy with the last output when it is detached.
func TestShellGetsWhatIsTypedDuringLastOutput(t *testing.T) {
	ln := listenAs(t, "work")
	c := startAttach(t, "work")
	conn := acceptTyping(t, ln, c)
	c.stopReading(conn)
	c.ptmx.WriteString("\x1b") // it could be the start of a key
	readInput(t, conn, "\x1b")
	conn.Close()
	c.ptmx.WriteString("ls\r")
	time.Sleep(50 * time.Millisecond)
	c.mu.Unlock()
	if got := c.unread(t); got != "ls\r" {
		t.Errorf("the shell gets %q", got)
	}
}

// The last output of the session would change the terminal again after the reset.
func TestResetComesLast(t *testing.T) {
	for range 5 {
		ln := listenAs(t, "work")
		c := startAttach(t, "work")
		c.stopReading(acceptTyping(t, ln, c))
		c.cmd.Process.Signal(syscall.SIGTERM)
		time.Sleep(20 * time.Millisecond)
		c.mu.Unlock()
		c.waitExit(t, `[detached from session "work", which is still running]`)
		if out := c.output(); strings.LastIndex(out, "\x00") > strings.LastIndex(out, "\x1b[?1049l") {
			t.Fatal("the last output comes after the reset")
		}
	}
}

// A paste into a session that takes no input is cut anywhere if the client has to end. The
// shell must not get the rest, but what is typed after it.
func TestShellDoesNotGetPasteForStuckSession(t *testing.T) {
	ln := listenAs(t, "work")
	c := startAttach(t, "work")
	acceptTyping(t, ln, c)
	go c.ptmx.WriteString("\x1b[200~" + strings.Repeat("a line of a big paste\r", 1<<20/22) + "\x1b[201~ls")
	time.Sleep(300 * time.Millisecond) // the session reads nothing of that
	c.cmd.Process.Signal(syscall.SIGTERM)
	if got := c.unread(t); got != "ls" {
		t.Errorf("the shell gets %d bytes: %.60q", len(got), got)
	}
}

func TestShellDoesNotGetPasteAfterFailedRestart(t *testing.T) {
	ln := listenAs(t, "work")
	c := startAttach(t, "work")
	conn := acceptTyping(t, ln, c)
	c.ptmx.WriteString("\x1b[200~one\r")
	readInput(t, conn, "one\r")
	WriteMsg(conn, MsgRestart, []byte("/nonexistent/termdesk"))
	for typ := byte(0); typ != MsgRestart; {
		var err error
		if typ, _, err = ReadMsg(conn); err != nil {
			t.Fatal(err)
		}
	}
	c.ptmx.WriteString("two\r\x1b[201~ls")
	if got := c.unread(t); got != "ls" {
		t.Errorf("the shell gets %q", got)
	}
}

// What is typed while a session starts gets lost if that fails. The shell must not get the
// rest of a paste.
func TestShellDoesNotGetPasteAfterFailedStart(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", shortTempDir(t))
	EnsureSocketDir()
	end := letStart(t)
	c := startAttach(t, "work")
	c.ptmx.WriteString("\x1b[200~one\r")
	c.waitFor(t, "started")
	end("no")
	time.Sleep(50 * time.Millisecond)
	c.ptmx.WriteString("two\r\x1b[201~ls")
	if got := c.unread(t); got != "ls" {
		t.Errorf("the shell gets %q", got)
	}
}

// The end of a paste may never come.
func TestDetachWithinPasteDoesNotWaitForever(t *testing.T) {
	ln := listenAs(t, "work")
	c := startAttach(t, "work")
	conn := acceptTyping(t, ln, c)
	c.ptmx.WriteString("\x1b[200~one\r")
	readInput(t, conn, "one\r")
	conn.Close()
	go func() { // the mouse moves
		for err := error(nil); err == nil && !strings.Contains(c.output(), "\x1b[?1003l"); time.Sleep(50 * time.Millisecond) {
			_, err = c.ptmx.WriteString("\x1b[<35;1;1M")
		}
	}()
	c.waitExit(t, `[detached from session "work", which is still running]`)
}

// A client is told to stop at a logout or when its terminal is closed.
func TestSignalledClientDetaches(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			ln := listenAs(t, "work")
			c := startAttach(t, "work")
			acceptTyping(t, ln, c)
			c.cmd.Process.Signal(sig)
			c.waitExit(t, `[detached from session "work", which is still running]`)
		})
	}
}

// A terminal that takes no more output blocks the client while it cleans up.
func TestRepeatedSignalEndsStuckClient(t *testing.T) {
	for name, detached := range map[string]bool{"attached": false, "detached": true} {
		t.Run(name, func(t *testing.T) {
			ln := listenAs(t, "work")
			c := startAttach(t, "work")
			conn := acceptTyping(t, ln, c)
			c.stopReading(conn)
			defer c.mu.Unlock()
			if detached {
				conn.Close()
				time.Sleep(50 * time.Millisecond)
			}
			for end := time.Now().Add(20 * time.Second); time.Now().Before(end); {
				c.cmd.Process.Signal(syscall.SIGTERM)
				select {
				case <-c.exited:
					return
				case <-time.After(100 * time.Millisecond):
				}
			}
			t.Fatal("client cannot be ended")
		})
	}
}

// Connecting replaces the client that is attached, so do not do it for a
// client that cannot show anything.
func TestAttachWithoutTerminalDoesNotConnect(t *testing.T) {
	ln := listenAs(t, "work")
	out, err := exec.Command(os.Args[0], "--attach", "work").CombinedOutput()
	if err == nil {
		t.Errorf("attached without a terminal, output %q", out)
	}
	ln.SetDeadline(time.Now().Add(100 * time.Millisecond))
	if conn, err := ln.Accept(); err == nil {
		conn.Close()
		t.Errorf("client connected without a terminal, output %q", out)
	}
}

func TestAttachRestoresTerminalWhenConnectingFails(t *testing.T) {
	for name, tt := range map[string]struct{ started, reason string }{
		"started":     {"yes", "cannot connect"},
		"not started": {"no", "the server does not start"},
		"no session":  {"", `session "gone" not found`},
		"first run":   {"", `session "gone" not found`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("XDG_RUNTIME_DIR", shortTempDir(t))
			if name != "first run" {
				EnsureSocketDir()
			}
			if tt.started != "" {
				letStart(t)(tt.started)
			}
			c := startAttach(t, "gone")
			<-c.exited
			if after, err := term.GetState(c.tty.Fd()); err != nil || !reflect.DeepEqual(after, c.before) {
				t.Errorf("terminal settings not restored: %+v, %v, want %+v", after, err, c.before)
			}
			c.waitFor(t, tt.reason)
			if _, rest, _ := strings.Cut(c.output(), marksPastes); !strings.Contains(rest, "\x1b[?2004l") {
				t.Errorf("the terminal still marks pastes: %q", c.output())
			}
		})
	}
}

const marksPastes = "\x1b[?2004h"

// startForTest returns what starts the session of a client: it waits until the test
// that has called letStart says how that has gone.
func startForTest() func() error {
	file := os.Getenv("TEST_START")
	if file == "" {
		return nil
	}
	return func() error {
		ttyprobe.Ask(os.Stdin, os.Stdout, "starting", "no answer", 100*time.Millisecond)
		fmt.Print("started")
		for {
			switch started, _ := os.ReadFile(file); string(started) {
			case "yes":
				return nil
			case "no":
				return errors.New("the server does not start")
			}
			time.Sleep(time.Millisecond)
		}
	}
}

func letStart(t *testing.T) (end func(started string)) {
	file := filepath.Join(t.TempDir(), "started")
	t.Setenv("TEST_START", file)
	return func(started string) {
		if err := os.WriteFile(file, []byte(started), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func (c *attachClient) waitFor(t *testing.T, text string) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !strings.Contains(c.output(), text); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("no %q: %q", text, c.output())
		}
	}
}

// A new session needs a moment to start. Enter has to arrive as such even then, not as
// Ctrl+J, and the lines of a paste must not turn into commands that are entered.
func TestTypingWhileSessionStarts(t *testing.T) {
	ln := listenAs(t, "work")
	end := letStart(t)
	c := startAttach(t, "work", syncAnswer)
	c.waitFor(t, "starting")
	if before, _, _ := strings.Cut(c.output(), "starting"); !strings.Contains(before, marksPastes) {
		t.Errorf("the terminal does not mark pastes yet: %q", c.output())
	}
	const typed = "ls\r\x03\x1a\x1b[200~one\rtwo\r\x1b[201~"
	c.ptmx.WriteString(typed)
	time.Sleep(20 * time.Millisecond)
	end("yes")
	ln.SetDeadline(time.Now().Add(20 * time.Second))
	conn, err := ln.Accept()
	if err != nil {
		t.Fatalf("client did not connect: %v, output %q", err, c.output())
	}
	defer conn.Close()
	if got := readInput(t, conn, "\x1b[201~"); got != typed {
		t.Errorf("the session gets %q, want %q", got, typed)
	}
	if strings.Contains(c.output(), "ls") {
		t.Errorf("the terminal shows what is typed: %q", c.output())
	}
}
