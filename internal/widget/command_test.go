package widget

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/creack/pty"
)

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestCommandTimeoutStopsEveryProcess(t *testing.T) {
	for name, script := range map[string]string{
		"pipeline":        `(sleep 2; touch "$1") | cat`,
		"SIGTERM ignored": `trap "" TERM; (sleep 2; touch "$1") | cat`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			survived := filepath.Join(t.TempDir(), "survived")
			start := time.Now()
			if _, err := commandOutput(100*time.Millisecond, "sh", "-c", script, "sh", survived); err == nil {
				t.Error("no error from a command that timed out")
			}
			if exists(survived) {
				t.Fatal("waited for the hanging child")
			}
			time.Sleep(time.Until(start.Add(2500 * time.Millisecond)))
			if exists(survived) {
				t.Fatal("child kept running after the timeout")
			}
		})
	}
}

// git removes its index.lock on SIGTERM. After SIGKILL alone the lock would stay
// and the user's next commit would fail.
func TestCommandTimeoutLetsCommandCleanUp(t *testing.T) {
	t.Parallel()
	lock := filepath.Join(t.TempDir(), "index.lock")
	script := `trap 'echo released >"$1"; exit 1' TERM; echo locked >"$1"; sleep 5`
	if _, err := commandOutput(300*time.Millisecond, "sh", "-c", script, "sh", lock); err == nil {
		t.Error("no error from a command that timed out")
	}
	if state, _ := os.ReadFile(lock); string(state) == "locked\n" {
		t.Fatal("command had no chance to clean up")
	}
}

func TestStopCommands(t *testing.T) {
	started := filepath.Join(t.TempDir(), "started")
	result := make(chan error, 1)
	go func() {
		_, err := commandOutput(time.Minute, "sh", "-c", `touch "$1"; sleep 5 | cat`, "sh", started)
		result <- err
	}()
	for deadline := time.Now().Add(5 * time.Second); !exists(started); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("command did not start")
		}
	}
	StopCommands()
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("no error from a command that was stopped")
		}
	case <-time.After(4 * time.Second):
		t.Fatal("command still running")
	}
}

// An interactive shell stops itself in a background process group of its
// terminal. The test runs itself again on a terminal to have one.
func TestRunCommandWithInteractiveShell(t *testing.T) {
	const onTerminal = "TERMDESK_TEST_ON_TERMINAL"
	if os.Getenv(onTerminal) != "" {
		if out, err := RunCommand("sh -ic 'echo ok'"); err != nil || out != "ok" {
			t.Fatalf("output=%q err=%v, want ok", out, err)
		}
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestRunCommandWithInteractiveShell$")
	cmd.Env = append(os.Environ(), onTerminal+"=1")
	terminal, err := pty.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer terminal.Close()
	out, _ := io.ReadAll(terminal)
	if err := cmd.Wait(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestRunCommandWithBackgroundChild(t *testing.T) {
	t.Parallel()
	finished := filepath.Join(t.TempDir(), "finished")
	out, err := RunCommand(`(sleep 2; touch "` + finished + `") & echo ok`)
	if err != nil || out != "ok" {
		t.Fatalf("output=%q err=%v, want ok", out, err)
	}
	if exists(finished) {
		t.Fatal("waited for the background child")
	}
	for deadline := time.Now().Add(10 * time.Second); !exists(finished); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("background child was killed")
		}
	}
}
