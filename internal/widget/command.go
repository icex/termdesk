package widget

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// commandGrace is how long to wait for a command to stop after SIGTERM, and for
// a background child that a finished command left behind to release its output.
const commandGrace = 500 * time.Millisecond

// builtinTimeout limits the commands of built-in widgets. Tests shorten it.
var builtinTimeout = 5 * time.Second

var runningGroups sync.Map // process group ID of every running command

// commandOutput runs a command and returns its standard output. After the
// timeout it stops the command and everything the command started.
func commandOutput(timeout time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout = &out
	// Not just a process group: in a background group of our terminal, an
	// interactive shell ("zsh -ic alias") stops itself.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error {
		// SIGTERM first: git then removes its index.lock, which SIGKILL would leave behind.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		time.Sleep(commandGrace)
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = commandGrace
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	runningGroups.Store(cmd.Process.Pid, nil)
	defer runningGroups.Delete(cmd.Process.Pid)

	err := cmd.Wait()
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil // the command itself succeeded
	}
	return out.Bytes(), err
}

// StopCommands hangs up every running command. Call it on exit: the commands have
// their own sessions, so the hangup that ends ours does not reach them.
func StopCommands() {
	runningGroups.Range(func(pgid, _ any) bool {
		// Not SIGTERM, which interactive shells ignore.
		_ = syscall.Kill(-pgid.(int), syscall.SIGHUP)
		return true
	})
}
