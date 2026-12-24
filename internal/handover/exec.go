package handover

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/gob"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// State is what a process of termdesk leaves to the build that goes on in its
// place.
type State struct {
	App    *App
	Server *Server
	Client *Client
}

// Save writes a state to a new private file in dir.
func Save(dir string, s State) (path string, err error) {
	f, err := os.CreateTemp(dir, "restart-*")
	if err != nil {
		return "", err
	}
	w := bufio.NewWriter(f)
	enc := gob.NewEncoder(w)
	if err := errors.Join(enc.Encode(Version), enc.Encode(s), w.Flush(), f.Close()); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// Load reads a state and deletes its file.
func Load(path string) (State, error) {
	defer os.Remove(path)
	return Peek(path)
}

// Peek reads a state and leaves its file alone.
func Peek(path string) (s State, err error) {
	f, err := os.Open(path)
	if err != nil {
		return s, err
	}
	defer f.Close()
	dec := gob.NewDecoder(bufio.NewReader(f))
	var version int
	if err := dec.Decode(&version); err != nil {
		return s, err
	}
	if version != Version {
		return s, fmt.Errorf("the session has state version %d, this build reads version %d", version, Version)
	}
	return s, dec.Decode(&s)
}

// checkTimeout is how long another build may take to read a state.
const checkTimeout = 5 * time.Second

// Accepted is what "termdesk --check-handover FILE" prints if this build can go
// on with the state in the file. Builds that do not know the option, and other
// programs, print something else.
var Accepted = fmt.Sprintf("termdesk-handover %d\n", Version)

// Check asks another build whether it can go on with the state in a file.
func Check(binary, path string) error {
	ctx, cancel := context.WithTimeout(context.Background(), checkTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "--check-handover", path)
	cmd.WaitDelay = 100 * time.Millisecond // programs that it has started keep its output open
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return fmt.Errorf("%s does not answer", binary)
	}
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
		reason, _, _ := bytes.Cut(exit.Stderr, []byte("\n"))
		return fmt.Errorf("%s cannot take over: %s", binary, cmp.Or(string(reason), exit.String()))
	}
	if err == nil && string(out) != Accepted {
		err = fmt.Errorf("%s cannot take over", binary)
	}
	return err
}

// Exec replaces this process by another build, which inherits the descriptors.
// It returns only if that fails.
func Exec(binary string, args []string, fds []int) error {
	undo, err := Inherit(fds)
	if err != nil {
		return err
	}
	defer undo()
	return fmt.Errorf("%s: %w", binary, syscall.Exec(binary, append([]string{binary}, args...), os.Environ()))
}

// Inherit makes the program that replaces this process inherit these descriptors
// and the standard ones, but no others: libraries open some without the flag for
// that. Until undo is called no other program is started, it would get them as well.
func Inherit(fds []int) (undo func(), err error) {
	syscall.ForkLock.Lock()
	for _, dir := range []string{"/proc/self/fd", "/dev/fd"} { // Linux, macOS
		files, _ := os.ReadDir(dir)
		for _, file := range files {
			if fd, err := strconv.Atoi(file.Name()); err == nil && fd > 2 {
				syscall.CloseOnExec(fd)
			}
		}
	}
	undo = func() {
		for _, fd := range fds {
			syscall.CloseOnExec(fd)
		}
		syscall.ForkLock.Unlock()
	}
	for _, fd := range fds {
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFD, 0); err != nil {
			undo()
			return nil, fmt.Errorf("descriptor %d: %w", fd, err)
		}
	}
	return undo, nil
}
