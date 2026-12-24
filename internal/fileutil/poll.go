package fileutil

import (
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Inherited returns the file for a descriptor from the program that this one has
// replaced. Programs that are started from now on do not get it as well.
func Inherited(fd int, name string) *os.File {
	syscall.CloseOnExec(fd)
	return Pollable(os.NewFile(uintptr(fd), name))
}

// Pollable reopens f in non-blocking mode, so that Close interrupts a pending
// Read, and so do deadlines. The pty package leaves its files in blocking mode,
// where neither has an effect until every process has let go of the terminal. If
// the system cannot poll f, it is returned as it is.
func Pollable(f *os.File) *os.File {
	fd, err := unix.FcntlInt(f.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return f
	}
	err = unix.SetNonblock(fd, true)
	p := os.NewFile(uintptr(fd), f.Name())
	if err != nil || p.SetDeadline(time.Time{}) != nil {
		_ = unix.SetNonblock(fd, false) // both descriptors share the mode
		_ = p.Close()
		return f
	}
	_ = f.Close()
	return p
}
