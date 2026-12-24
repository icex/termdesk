package session

import (
	"bytes"
	"net"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/charmbracelet/x/term"
	"github.com/creack/pty"
)

// attachClient is a client process on a terminal of its own.
type attachClient struct {
	cmd       *exec.Cmd
	ptmx, tty *os.File
	before    *term.State
	exited    chan struct{}
	knowsSync atomic.Bool // the terminal answers the question for mode 2026

	mu  sync.Mutex
	out bytes.Buffer
}

func startAttach(t *testing.T, name string) *attachClient {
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
			if c.knowsSync.Load() && bytes.Contains(buf[:n], []byte("\x1b[?2026$p")) {
				ptmx.Write([]byte("\x1b[?2026;2$y"))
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
	ln := listenAs(t, "work")
	c := startAttach(t, "work")
	conn := acceptTyping(t, ln, c)
	c.mu.Lock() // stops reading from the terminal
	defer c.mu.Unlock()
	conn.SetWriteDeadline(time.Now().Add(500 * time.Millisecond))
	for WriteMsg(conn, MsgOutput, make([]byte, 1<<16)) == nil {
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
	t.Setenv("XDG_RUNTIME_DIR", shortTempDir(t))
	EnsureSocketDir()
	c := startAttach(t, "gone")
	<-c.exited
	if after, err := term.GetState(c.tty.Fd()); err != nil || !reflect.DeepEqual(after, c.before) {
		t.Errorf("terminal settings not restored: %+v, %v, want %+v", after, err, c.before)
	}
	for end := time.Now().Add(5 * time.Second); !strings.Contains(c.output(), "cannot connect"); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("no reason given: %q", c.output())
		}
	}
}
