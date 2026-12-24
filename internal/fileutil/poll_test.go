package fileutil

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"golang.org/x/sys/unix"
)

func TestPollableKeepsFileThatCannotBePolled(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("epoll refuses regular files, kqueue does not")
	}
	f, err := os.Create(filepath.Join(t.TempDir(), "regular"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if got := Pollable(f); got != f {
		t.Fatal("got another file")
	}
	if flags, err := unix.FcntlInt(f.Fd(), unix.F_GETFL, 0); err != nil || flags&unix.O_NONBLOCK != 0 {
		t.Errorf("file left in non-blocking mode (flags %#x, %v)", flags, err)
	}
	if _, err := f.WriteString("still usable"); err != nil {
		t.Error(err)
	}
}

func TestInheritedIsNotPassedOn(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	regular, err := os.Create(filepath.Join(t.TempDir(), "regular"))
	if err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]*os.File{"pipe": r, "cannot be polled": regular} {
		fd, err := unix.Dup(int(f.Fd())) // the next program gets such a descriptor
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
		got := Inherited(fd, name)
		if flags, err := unix.FcntlInt(got.Fd(), unix.F_GETFD, 0); err != nil || flags&unix.FD_CLOEXEC == 0 {
			t.Errorf("%s: other programs get it as well (flags %#x, %v)", name, flags, err)
		}
		w.WriteString("x")
		if _, err := got.Read(make([]byte, 1)); err != nil && err != io.EOF {
			t.Errorf("%s: %v", name, err)
		}
		got.Close()
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err != unix.EBADF {
			t.Errorf("%s: descriptor left open: %v", name, err)
		}
	}
}
