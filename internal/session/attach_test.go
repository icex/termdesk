package session

import (
	"bytes"
	"net"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"sync"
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
