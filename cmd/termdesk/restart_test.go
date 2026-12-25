package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/cvt"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/creack/pty"

	"github.com/icex/termdesk/internal/app"
	"github.com/icex/termdesk/internal/clientenv"
	"github.com/icex/termdesk/internal/handover"
	"github.com/icex/termdesk/internal/session"
	"github.com/icex/termdesk/internal/terminal"
	"github.com/icex/termdesk/internal/widget"
	"github.com/icex/termdesk/internal/window"
	"github.com/icex/termdesk/pkg/geometry"
)

func TestCheckRefuses(t *testing.T) {
	if err := session.EnsureSocketDir(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := func(name, commands string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+commands+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	other, err := exec.LookPath("true")
	if err != nil {
		t.Fatal(err)
	}
	// If the check accepts one of them, the descriptor still prevents the exec.
	state := handover.App{Width: 80, Height: 24, Quake: &handover.Terminal{Fd: -1}}
	for name, build := range map[string]struct{ binary, reason string }{
		"missing":       {filepath.Join(dir, "missing"), "no such file"},
		"directory":     {dir, "permission denied"},
		"other program": {other, "cannot take over"},
		"hangs":         {script("hangs", "sleep 30"), "does not answer"},
		"other version": {script("version", "echo termdesk-handover 2"), "cannot take over"},
		"refuses":       {script("refuses", "echo termdesk-handover 1; echo the reason >&2; echo more >&2; exit 1"), "the reason"},
		"chatty":        {script("chatty", "echo termdesk-handover 1; echo more"), "cannot take over"},
		"damaged state": {script("this", testRunsMain+"=1 exec '"+os.Args[0]+"' \"$@\""), "cannot take over: invalid terminal"},
	} {
		start := time.Now()
		err := execApp(build.binary, state)
		if err == nil || !strings.Contains(err.Error(), build.reason) || strings.Contains(err.Error(), "\n") {
			t.Errorf("%s: got %q, want a line with %q", name, err, build.reason)
		}
		if took := time.Since(start); took > 6*time.Second {
			t.Errorf("%s: took %v", name, took)
		}
	}
	if left, err := os.ReadDir(session.SocketDir()); err != nil || len(left) != 0 {
		t.Errorf("left behind: %v, %v", left, err)
	}
}

// goOnAsAnotherBuild is what the app does in a restart, in a process of its own.
func goOnAsAnotherBuild() error {
	if err := session.EnsureSocketDir(); err != nil {
		return err
	}
	go widget.RunCommand("echo $$ > widget; exec sleep 100")
	term, err := terminal.New("/bin/sh", nil, 78, 20, 8, 16, "")
	if err != nil {
		return err
	}
	go func() {
		buf := make([]byte, 4096)
		for {
			if _, err := term.ReadOnce(buf); err != nil {
				return
			}
		}
	}()
	term.SendText("until [ -s widget ]; do sleep 0.1; done; x=kept; echo pid $$\r")
	for !regexp.MustCompile(`pid \d+`).MatchString(term.CaptureFullBuffer(100)) {
		time.Sleep(5 * time.Millisecond)
	}
	if err := term.Pause(5 * time.Second); err != nil {
		return err
	}
	state, err := term.CaptureState()
	if err != nil {
		return err
	}
	w := window.NewWindow("w", "shell", geometry.Rect{X: 5, Y: 2, Width: 80, Height: 22}, nil)
	w.Focused = true
	os.Setenv(testRunsMain, "1")
	return execApp(os.Args[0], handover.App{Width: 100, Height: 30, TerminalMode: true, Active: handover.Workspace{
		Windows:   []handover.Window{{Window: *w}},
		Terminals: map[string]handover.Terminal{"w": state},
	}})
}

func TestAppGoesOnAsAnotherBuild(t *testing.T) {
	if os.Getenv(testIsApp) != "" {
		t.Fatal(goOnAsAnotherBuild())
	}
	dir := t.TempDir()
	config := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(config, []byte("tour_completed = true\nanimations = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	app := exec.Command(os.Args[0], "-test.run=^TestAppGoesOnAsAnotherBuild$")
	app.Dir = dir
	app.Env = []string{testIsApp + "=1", "PATH=" + os.Getenv("PATH"), "TERM=xterm-256color", "XDG_RUNTIME_DIR=" + dir,
		"HOME=" + dir, "TERMDESK_HOME=" + dir, "TERMDESK_CONFIG_PATH=" + config}
	host, err := pty.StartWithSize(app, &pty.Winsize{Rows: 30, Cols: 100})
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	ended := make(chan error, 1)
	go func() { ended <- app.Wait() }()
	defer app.Process.Kill()

	screen := cvt.NewSafeEmulator(100, 30)
	defer screen.Close()
	go io.Copy(host, screen)
	start := make([]byte, 15)
	if _, err := io.ReadFull(host, start); err != nil {
		t.Fatal(err)
	}
	if want := "\x1b\\\x1b]8;;\x1b\\\x1b[m"; !strings.HasPrefix(string(start), want) {
		t.Errorf("starts with %q, an unfinished image or link would swallow the first frame", start)
	}
	screen.Write(start)
	var output lockedBuffer
	go io.Copy(io.MultiWriter(screen, &output), host)
	waitFor := func(pattern string) []string {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			text := screen.Text(uv.Pos(0, 0), uv.Pos(99, 29))
			if match := regexp.MustCompile(pattern).FindStringSubmatch(text); match != nil {
				return match
			}
			if time.Now().After(end) {
				t.Fatalf("waited in vain for %q, the screen shows:\n%s", pattern, text)
			}
		}
	}

	pid := waitFor(`pid (\d+)`)[1]
	fmt.Fprintf(host, "echo $x $$ $((6*7))\r")
	waitFor("kept " + pid + " 42")
	select {
	case err := <-ended:
		t.Errorf("the app has ended: %v", err)
	default:
	}
	// The server tells only an app that it has started itself that it can do that.
	for _, sequence := range []string{ansi.SetModeSynchronizedOutput, ansi.SetModeUnicodeCore} {
		for end := time.Now().Add(20 * time.Second); !strings.Contains(output.String(), sequence); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				t.Errorf("%q is not used after a restart", sequence)
				break
			}
		}
	}
	var command int
	if data, err := os.ReadFile(filepath.Join(dir, "widget")); err != nil {
		t.Error(err)
	} else if _, err := fmt.Sscan(string(data), &command); err != nil {
		t.Error(err)
	} else if err := syscall.Kill(command, 0); err != syscall.ESRCH {
		t.Errorf("the command of a widget is still there: %v", err)
	}
	if left, err := filepath.Glob(filepath.Join(dir, "termdesk", "*")); err != nil || len(left) != 0 {
		t.Errorf("left behind: %v, %v", left, err)
	}
}

// lockedBuffer can be read while something is written to it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(data)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// The session is the one that the command is typed in, unless it is named.
func TestRestartCommandFindsSession(t *testing.T) {
	for _, tt := range []struct {
		env, want string
		args      []string
	}{
		{"", `"default"`, nil},
		{"/run/user/1/termdesk/work.env", `"work"`, nil},
		{"/run/user/1/termdesk/work.env", `"other"`, []string{"other"}},
	} {
		cmd := exec.Command(os.Args[0], append([]string{"restart"}, tt.args...)...)
		cmd.Env = append(os.Environ(), testRunsMain+"=1", "TERMDESK=1", clientenv.PathVar+"="+tt.env)
		out, err := cmd.CombinedOutput()
		if want := "termdesk: session " + tt.want + " not found\n"; err == nil || string(out) != want {
			t.Errorf("in %q with %q: got %q, %v, want %q", tt.env, tt.args, out, err, want)
		}
	}
}

func TestCheckOfOtherStates(t *testing.T) {
	for name, state := range map[string]handover.State{
		"server": {Server: &handover.Server{Pty: 5}},
		"client": {Client: &handover.Client{Sync: true}},
		"empty":  {},
	} {
		path, err := handover.Save(t.TempDir(), state)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(os.Args[0], "--check-handover", path)
		cmd.Env = append(os.Environ(), testRunsMain+"=1")
		out, err := cmd.Output()
		if accepted := err == nil && string(out) == handover.Accepted; accepted != (name != "empty") {
			t.Errorf("%s: got %q, %v", name, out, err)
		}
	}
}

// history is a model that notes what it gets.
type history struct{ got *[]string }

func (h history) Init() tea.Cmd  { return nil }
func (h history) View() tea.View { return tea.NewView("") }

func (h history) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		time.Sleep(time.Millisecond) // more is read in the meantime
		*h.got = append(*h.got, msg.String())
		if msg.String() == "q" {
			return h, tea.Quit
		}
	case tea.PasteMsg:
		*h.got = append(*h.got, msg.Content)
	case tea.ClipboardMsg:
		*h.got = append(*h.got, fmt.Sprintf("%c %s", msg.Selection, msg.Content))
	case tea.ModeReportMsg:
		*h.got = append(*h.got, "a report")
	case app.RestartMsg:
		*h.got = append(*h.got, "restart")
		msg.Failed <- errors.New("no such build")
	}
	return h, nil
}

// Bubble Tea reads ahead, and what it has read is lost with it.
func TestRestartComesAfterEarlierInput(t *testing.T) {
	in, keyboard, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer keyboard.Close()
	var r restarts
	var got []string
	p := tea.NewProgram(history{&got}, append(inputOptions(in, &r), tea.WithOutput(io.Discard))...)
	ended := make(chan error, 1)
	go func() {
		_, err := p.Run()
		ended <- err
	}()
	mark := ansi.ReportMode(session.InputEnd, ansi.ModeNotRecognized)
	err = r.request("/some/build", func() error {
		_, err := keyboard.WriteString(strings.Repeat("k", 100) + "\x1b[200~text\x1b[201~\x1b" + mark)
		return err
	})
	if err == nil || err.Error() != "no such build" {
		t.Errorf("got %v", err)
	}
	keyboard.WriteString(mark + "q") // nobody has asked for that one
	if err := <-ended; err != nil {
		t.Error(err)
	}
	if want := append(slices.Repeat([]string{"k"}, 100), "text", "esc", "restart", "q"); !slices.Equal(got, want) {
		t.Errorf("got %q", got)
	}
}

func TestPastesInProgram(t *testing.T) {
	in, keyboard, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	defer keyboard.Close()
	huge := strings.Repeat("\x1b[31mred\x1b[m\r", 100000)
	go func() {
		for _, typed := range []string{
			"a\x1b[200~\x1b]0;title", "\x1b[201~b", "\x1b[200~\x1b[201~0\x1b[200~\x90\x1b[20", "1~1",
			"\x1b\x1b[200~" + huge + "\x1b[201~", "\x1b]52;p;Y2xpcGJvYXJk\x1b\\q",
		} {
			io.WriteString(keyboard, typed)
			time.Sleep(10 * time.Millisecond)
		}
	}()
	var got []string
	p := tea.NewProgram(history{&got}, append(inputOptions(in, new(restarts)), tea.WithOutput(io.Discard))...)
	timeout := time.AfterFunc(20*time.Second, p.Kill)
	defer timeout.Stop()
	if _, err := p.Run(); err != nil {
		t.Error(err)
	}
	if want := []string{"a", "\x1b]0;title", "b", "", "0", "", "1", "esc", huge, "p clipboard", "q"}; !slices.Equal(got, want) {
		t.Errorf("got %.300q", got)
	}
}

// timeouts is a model that gets a timeout after each key.
type timeouts struct{ arriving chan bool }

func (m timeouts) Init() tea.Cmd  { return nil }
func (m timeouts) View() tea.View { return tea.NewView("") }

func (m timeouts) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		if msg.String() == "q" {
			return m, tea.Quit
		}
		return m, func() tea.Msg { return app.ClipboardTimeoutMsg{} }
	case app.ClipboardTimeoutMsg:
		m.arriving <- msg.Arriving
	}
	return m, nil
}

// The app waits longer for the clipboard if a part of it has come.
func TestTimeoutTellsThatClipboardArrives(t *testing.T) {
	in, keyboard, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	defer keyboard.Close()
	m := timeouts{make(chan bool, 1)}
	p := tea.NewProgram(m, append(inputOptions(in, new(restarts)), tea.WithOutput(io.Discard))...)
	timeout := time.AfterFunc(20*time.Second, p.Kill)
	defer timeout.Stop()
	go func() {
		for _, tt := range []struct {
			input string
			want  bool
		}{{"a", false}, {"a\x1b]52;c;QQ", true}, {"==\aa", false}} {
			io.WriteString(keyboard, tt.input)
			if got := <-m.arriving; got != tt.want {
				t.Errorf("after %q: arriving %v", tt.input, got)
			}
		}
		io.WriteString(keyboard, "q")
	}()
	if _, err := p.Run(); err != nil {
		t.Error(err)
	}
}

func TestRestartDoesNotWaitForever(t *testing.T) {
	defer func(d time.Duration) { inputTimeout = d }(inputTimeout)
	inputTimeout = 20 * time.Millisecond
	var r restarts
	if err := r.request("/some/build", func() error { return nil }); err == nil || err.Error() != "the desktop is busy" {
		t.Errorf("got %v", err)
	}
	mark := tea.ModeReportMsg{Mode: session.InputEnd}
	if msg := r.filter(nil, mark); msg != nil {
		t.Errorf("begins although it was given up: %#v", msg)
	}
	err := r.request("/some/build", func() error {
		restart := r.filter(nil, mark).(app.RestartMsg)
		time.AfterFunc(5*inputTimeout, func() { restart.Failed <- errors.New("no such build") })
		return nil
	})
	if err == nil || err.Error() != "no such build" {
		t.Errorf("one that has begun ends with %v", err)
	}
}
