package handover

import (
	"bytes"
	"encoding/gob"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	tea "charm.land/bubbletea/v2"
	"golang.org/x/sys/unix"

	"github.com/icex/termdesk/internal/window"
)

func TestStateFileIsPrivate(t *testing.T) {
	path, err := Save(t.TempDir(), State{App: &App{Width: 80}})
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode() != 0o600 {
		t.Fatalf("mode %v, %v", info.Mode(), err)
	}
	for _, read := range []func(string) (State, error){Peek, Load} {
		if s, err := read(path); err != nil || s.App == nil || s.App.Width != 80 {
			t.Errorf("%+v, %v", s.App, err)
		}
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the file is still there: %v", err)
	}
}

func TestFailedSaveLeavesNothingBehind(t *testing.T) {
	dir := t.TempDir()
	unknown := Window{Window: window.Window{Content: struct{ tea.Model }{}}}
	if _, err := Save(dir, State{App: &App{Active: Workspace{Windows: []Window{unknown}}}}); err == nil {
		t.Fatal("saved something that cannot be read")
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Errorf("left behind: %v, %v", left, err)
	}
}

func TestOtherVersionIsRefused(t *testing.T) {
	var file bytes.Buffer
	enc := gob.NewEncoder(&file)
	if err := enc.Encode(Version + 1); err != nil {
		t.Fatal(err)
	}
	if err := enc.Encode("something else"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(path, file.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Peek(path); err == nil || !strings.Contains(err.Error(), "version 2") {
		t.Errorf("%v does not tell the version", err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Peek(path); err == nil {
		t.Error("an empty file is accepted")
	}
}

func inherited(t *testing.T, f *os.File) bool {
	t.Helper()
	flags, err := unix.FcntlInt(f.Fd(), unix.F_GETFD, 0)
	if err != nil {
		t.Fatal(err)
	}
	return flags&unix.FD_CLOEXEC == 0
}

func TestInheritUndo(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()

	undo, err := Inherit([]int{int(r.Fd()), int(w.Fd())})
	if err != nil {
		t.Fatal(err)
	}
	if !inherited(t, r) || !inherited(t, w) {
		t.Error("the next program does not get the descriptors")
	}
	undo()
	if inherited(t, r) || inherited(t, w) {
		t.Error("programs started later would get the descriptors")
	}

	for what, fail := range map[string]func() error{
		"descriptor": func() error { _, err := Inherit([]int{int(r.Fd()), -1}); return err },
		"program":    func() error { return Exec("/no/such/program", nil, []int{int(r.Fd())}) },
	} {
		if err := fail(); err == nil {
			t.Errorf("missing %s: no error", what)
		}
		if inherited(t, r) {
			t.Errorf("missing %s: programs started later would get the descriptor", what)
		}
	}
	if err := exec.Command("true").Run(); err != nil {
		t.Error(err) // hangs if the lock is still held
	}
}

// Bubble Tea opens an epoll descriptor like this one. Each restart left another.
func TestNothingElseIsInherited(t *testing.T) {
	fd, err := syscall.Open(os.DevNull, syscall.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(fd), "careless")
	defer f.Close()
	if !inherited(t, f) {
		t.Fatal("the test needs a descriptor that is inherited")
	}
	undo, err := Inherit(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer undo()
	if inherited(t, f) {
		t.Error("another build gets a descriptor that it does not know")
	}
	for _, f := range []*os.File{os.Stdin, os.Stdout, os.Stderr} {
		if !inherited(t, f) {
			t.Errorf("another build does not get %s", f.Name())
		}
	}
}
