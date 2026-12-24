package main

import (
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/icex/termdesk/internal/session"
)

// TestMain lets the test binary stand in for the server that createAndAttach
// starts. It reports its pid and ends together with the test process.
func TestMain(m *testing.M) {
	if os.Getenv(testRunsMain) != "" {
		main()
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "--server" {
		os.WriteFile(os.Getenv("TEST_SERVER_PID"), []byte(strconv.Itoa(os.Getpid())), 0o600)
		parent := os.Getppid()
		for i := 0; i < 1000 && os.Getppid() == parent; i++ {
			time.Sleep(20 * time.Millisecond)
		}
		return
	}

	if os.Getenv(testIsApp) != "" {
		os.Exit(m.Run()) // started by a test that has set everything up
	}

	// Keep away from the user's sessions and settings.
	dir, err := os.MkdirTemp("", "termdesk-test-*")
	if err != nil {
		panic(err)
	}
	for _, name := range []string{"HOME", "XDG_RUNTIME_DIR", "XDG_CONFIG_HOME", "TERMDESK_HOME"} {
		os.Setenv(name, dir)
	}
	os.Setenv("TERMDESK_CONFIG_PATH", dir+"/config.toml")
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// fakeSession is a session that createAndAttach waits for and attaches to.
type fakeSession struct {
	session.Adapter
	exists func() bool
	attach func()
}

func (s fakeSession) SessionExists(string) bool { return s.exists() }
func (s fakeSession) Attach(string) error       { s.attach(); return nil }

// createTestSession runs createAndAttach with a stand-in server. Once the
// server runs and ready returns true, attach is called with its pid.
func createTestSession(t *testing.T, ready func() bool, attach func(pid int)) {
	t.Helper()
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "server")
	t.Setenv("TEST_SERVER_PID", pidFile)
	t.Setenv("XDG_RUNTIME_DIR", dir)
	t.Setenv("TERMDESK_GRAPHICS", "kitty") // do not ask the terminal of whoever runs the tests
	t.Setenv("TERMDESK_SIXEL", "1")
	serverPid := func() int {
		data, _ := os.ReadFile(pidFile)
		pid, _ := strconv.Atoi(string(data))
		return pid
	}
	createAndAttach(fakeSession{
		Adapter: session.NewAdapter(),
		exists:  func() bool { return serverPid() > 0 && ready() },
		attach:  func() { attach(serverPid()) },
	}, "test")
}

func TestCreateWaitsForSlowServer(t *testing.T) {
	attached := false
	ready := time.Now().Add(1500 * time.Millisecond)
	createTestSession(t, func() bool { return time.Now().After(ready) }, func(int) { attached = true })
	if !attached {
		t.Error("did not attach to the server that took 1.5 seconds to start")
	}
}

// The server is a child of the client that created the session. Unless that
// client waits for it, a killed server stays a zombie and looks alive.
func TestCreateReapsKilledServer(t *testing.T) {
	createTestSession(t, func() bool { return true }, func(pid int) {
		syscall.Kill(pid, syscall.SIGKILL)
		for end := time.Now().Add(5 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("killed server still looks alive")
			}
		}
	})
}
