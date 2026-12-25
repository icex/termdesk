package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/icex/termdesk/internal/session"
	"github.com/icex/termdesk/internal/ttyprobe"
)

// TestMain lets the test binary stand in for the server that startServer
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
	dir, err := os.MkdirTemp("/tmp", "td-") // short: the path of a socket has a limit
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

// shortTempDir is like t.TempDir, whose path can be too long for a socket on macOS.
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "td-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// fakeSession is a session that createAndAttach waits for and attaches to.
type fakeSession struct {
	session.Adapter
	exists func() bool
	attach func()
}

func (s fakeSession) SessionExists(string) bool { return s.exists() }

func (s fakeSession) Attach(_ string, start func() error) error {
	if start != nil {
		if err := start(); err != nil {
			return err
		}
	}
	s.attach()
	return nil
}

// createTestSession runs createAndAttach with a stand-in server. Once the
// server runs and ready returns true, attach is called with its pid.
func createTestSession(t *testing.T, ready func() bool, attach func(pid int)) {
	t.Helper()
	dir := shortTempDir(t)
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

// knownTerminal creates a session on the terminal of this process and prints what it
// knows about it, and what the user has typed meanwhile.
func knownTerminal() {
	pidFile := os.Getenv("TEST_SERVER_PID")
	exists := func() bool {
		data, _ := os.ReadFile(pidFile)
		return len(data) > 0
	}
	attach := func() {
		fmt.Printf("emoji %q, graphics %q, sixel %q, typed %q\n", os.Getenv("TERMDESK_EMOJI_WIDTH"),
			os.Getenv("TERMDESK_GRAPHICS"), os.Getenv("TERMDESK_SIXEL"), ttyprobe.Typed(nil))
	}
	createOrAttach(fakeSession{Adapter: session.NewAdapter(), exists: exists, attach: attach}, "test")
}

// A new session asks the terminal how wide emoji are and which images it can show. Keys
// that are typed meanwhile and look like the end of an answer must not change that.
func TestNewSessionKnowsItsTerminal(t *testing.T) {
	if os.Getenv(testIsApp) != "" {
		knownTerminal()
		return
	}
	const position, graphics, attributes = "\x1b[6n", "\x1b_Ga=q", "\x1b[c"
	for name, tt := range map[string]struct {
		answers map[string]string
		want    string
	}{
		"silent": {nil, `emoji "", graphics "", sixel "", typed ""`},
		"kitty graphics": {map[string]string{position: "\x1b[1;2R", graphics: "\x1b_Gi=31415926;OK\x1b\\", attributes: "\x1b[?62;c"},
			`emoji "", graphics "kitty", sixel "", typed ""`},
		"both kinds, wide emoji": {map[string]string{position: "\x1b[24;3R", graphics: "\x1b_Gi=31415926;OK\x1b\\", attributes: "\x1b[?62;4;22c"},
			`emoji "2", graphics "kitty", sixel "1", typed ""`},
		"sixel at the end": {map[string]string{position: "\x1b[?24;3R", attributes: "\x1b[?63;1;4c"},
			`emoji "2", graphics "sixel", sixel "1", typed ""`},
		"kitty graphics refused": {map[string]string{position: "\x1b[24;3;1R", graphics: "\x1b_Gi=31415926;ENOTSUP:no\x1b\\", attributes: "\x1b[?62;14;40c"},
			`emoji "", graphics "", sixel "", typed ""`},
		"typed before the answers": {map[string]string{position: "Rc;3\x1b[24;3R", graphics: "OK\\\x1b_Gi=31415926;EINVAL\x1b\\", attributes: "cd ;4;c\x1b[?62;4c"},
			`emoji "2", graphics "sixel", sixel "1", typed "Rc;3OK\\cd ;4;c"`},
		"typed but not answered": {map[string]string{position: ";3R", graphics: "OK\x1b\\", attributes: "a;4;c"},
			`emoji "", graphics "", sixel "", typed ";3ROK\x1b\\a;4;c"`},
		"slow connection": {map[string]string{graphics: "a\x1b[24;3Rb", attributes: "c\x1b_Gi=31415926;OK\x1b\\d"},
			`emoji "", graphics "", sixel "", typed "abcd"`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := shortTempDir(t)
			client := exec.Command(os.Args[0], "-test.run=^TestNewSessionKnowsItsTerminal$")
			client.Dir = dir
			client.Env = []string{testIsApp + "=1", "TEST_SERVER_PID=" + filepath.Join(dir, "server"), "PATH=" + os.Getenv("PATH"),
				"HOME=" + dir, "XDG_RUNTIME_DIR=" + dir, "TERMDESK_HOME=" + dir}
			host, err := pty.Start(client)
			if err != nil {
				t.Fatal(err)
			}
			defer host.Close()
			defer client.Wait()
			defer client.Process.Kill()

			var output string
			buf := make([]byte, 4096)
			for !strings.Contains(output, "typed ") || !strings.HasSuffix(output, "\n") {
				n, err := host.Read(buf)
				if err != nil {
					t.Fatalf("%v after %q", err, output)
				}
				output += string(buf[:n])
				for question, answer := range tt.answers {
					if strings.Contains(string(buf[:n]), question) {
						host.WriteString(answer)
					}
				}
			}
			if !strings.Contains(output, tt.want+"\r\n") {
				t.Errorf("the session gets %q, want %s", output, tt.want)
			}
		})
	}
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
