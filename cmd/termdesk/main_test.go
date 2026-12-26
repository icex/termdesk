package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/creack/pty"
)

func TestPrintUsage(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	stdout := os.Stdout
	os.Stdout = w
	printUsage()
	w.Close()
	os.Stdout = stdout

	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	out := string(data)
	if !strings.Contains(out, "termdesk - A retro TUI desktop environment") {
		t.Fatalf("missing header in output")
	}
	if !strings.Contains(out, "Usage:") {
		t.Fatalf("missing usage section")
	}
}

// testIsApp is set in processes in which the test binary runs the app.
const testIsApp = "TERMDESK_TEST_IS_APP"

// testRunsMain is set in processes in which the test binary is termdesk.
const testRunsMain = "TERMDESK_TEST_RUNS_MAIN"

// Widget commands have their own sessions, so nothing but the app can end them.
func TestWidgetCommandsEndWithTheApp(t *testing.T) {
	if os.Getenv(testIsApp) != "" {
		runApp("")
		return
	}
	appears := func(path string, within time.Duration) bool {
		for end := time.Now().Add(within); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if _, err := os.Stat(path); err == nil {
				return true
			}
		}
		return false
	}
	for name, signal := range map[string]os.Signal{"quit": syscall.SIGTERM, "hangup": syscall.SIGHUP} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			config := filepath.Join(dir, "config.toml")
			started, survived := filepath.Join(dir, "started"), filepath.Join(dir, "survived")
			err := os.WriteFile(config, []byte(`enabled_widgets = "slow"
[[custom_widgets]]
name = "slow"
command = "touch '`+started+`'; sleep 3; touch '`+survived+`'"
`), 0o600)
			if err != nil {
				t.Fatal(err)
			}

			app := exec.Command(os.Args[0], "-test.run=^TestWidgetCommandsEndWithTheApp$")
			app.Dir = dir
			// Pass nothing else on: the tests may run inside a termdesk session.
			app.Env = []string{testIsApp + "=1", "PATH=" + os.Getenv("PATH"), "TERM=xterm-256color",
				"HOME=" + dir, "TERMDESK_HOME=" + dir, "TERMDESK_CONFIG_PATH=" + config}
			terminal, err := pty.Start(app)
			if err != nil {
				t.Fatal(err)
			}
			defer terminal.Close()
			go io.Copy(io.Discard, terminal)
			defer func() {
				_ = app.Process.Kill()
				_ = app.Wait()
			}()

			if !appears(started, 10*time.Second) {
				t.Fatal("widget command did not start")
			}
			if err := app.Process.Signal(signal); err != nil {
				t.Fatal(err)
			}
			if appears(survived, 4*time.Second) {
				t.Fatal("widget command outlived the app")
			}
		})
	}
}

// resizedModel notes the sizes that it gets. The terminal gets its size at the last moment
// before Bubble Tea listens for changes, but after it has looked at the size.
type resizedModel struct {
	tty   *os.File
	sizes chan tea.WindowSizeMsg
}

func (m resizedModel) Init() tea.Cmd {
	pty.Setsize(m.tty, &pty.Winsize{Rows: 33, Cols: 110})
	syscall.Kill(os.Getpid(), syscall.SIGWINCH)
	time.Sleep(20 * time.Millisecond)
	return nil
}

func (m resizedModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if size, ok := msg.(tea.WindowSizeMsg); ok {
		m.sizes <- size
	}
	return m, nil
}

func (m resizedModel) View() tea.View { return tea.NewView("") }

// A client attaches while the app starts, on a busy machine at any moment of that.
func TestSizeAtTheStartArrives(t *testing.T) {
	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer ptmx.Close()
	defer tty.Close()
	pty.Setsize(tty, &pty.Winsize{Rows: 24, Cols: 80})
	go io.Copy(io.Discard, ptmx)
	sizes := make(chan tea.WindowSizeMsg, 10)
	p := tea.NewProgram(resizedModel{tty, sizes}, tea.WithInput(nil), tea.WithOutput(tty), tea.WithoutSignalHandler())
	repeatFirstResize(p)
	go p.Run()
	defer p.Kill()
	for timeout := time.After(5 * time.Second); ; {
		select {
		case size := <-sizes:
			if size.Width == 110 && size.Height == 33 {
				return
			}
		case <-timeout:
			t.Fatal("the app does not get the size of the terminal")
		}
	}
}
