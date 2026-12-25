package session

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"github.com/icex/termdesk/internal/fileutil"
	"golang.org/x/sys/unix"
)

// DefaultSession is the name used when no session name is specified.
const DefaultSession = "default"

// SocketDir returns the directory for session sockets.
func SocketDir() string {
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		return filepath.Join(dir, "termdesk")
	}
	if dir := os.Getenv("TMPDIR"); dir != "" {
		return filepath.Join(dir, fmt.Sprintf("termdesk-%d", os.Getuid()))
	}
	if dir := os.Getenv("PREFIX"); dir != "" {
		return filepath.Join(dir, "var", "run", "termdesk")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".cache", "termdesk")
	}
	return fmt.Sprintf("/tmp/termdesk-%d", os.Getuid())
}

// sanitizeSessionName ensures session names are safe for use in file paths.
// Strips directory components and restricts to alphanumeric, dash, underscore,
// and dot characters to prevent path traversal attacks.
func sanitizeSessionName(name string) string {
	name = filepath.Base(name) // strip directory components
	var sb strings.Builder
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.' {
			sb.WriteRune(r)
		}
	}
	result := sb.String()
	if result == "" || result == "." || result == ".." {
		return DefaultSession
	}
	return result
}

// SocketPath returns the full path for a named session socket.
func SocketPath(name string) string {
	return filepath.Join(SocketDir(), sanitizeSessionName(name)+".sock")
}

// maxSocketPath is the length of the longest path that a socket can have: 107
// bytes on Linux, 103 on macOS.
const maxSocketPath = len(unix.RawSockaddrUnix{}.Path) - 1

// CheckName returns an error if a name is too long for a session.
func CheckName(name string) error {
	path := SocketPath(name)
	if excess := len(path) - maxSocketPath; excess > 0 {
		return fmt.Errorf("session name %q is too long by %d characters (the path of its socket, %s, can have %d)",
			name, excess, path, maxSocketPath)
	}
	return nil
}

// PidPath returns the path to the PID file for a named session.
func PidPath(name string) string {
	return filepath.Join(SocketDir(), sanitizeSessionName(name)+".pid")
}

// ClientEnvPath returns the path to the display environment recorded by the
// most recently attached client of a named session.
func ClientEnvPath(name string) string {
	return filepath.Join(SocketDir(), sanitizeSessionName(name)+".env")
}

// EnsureSocketDir creates the socket directory with 0700 permissions.
func EnsureSocketDir() error {
	dir := SocketDir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	return validateSocketDir()
}

func validateSocketDir() error {
	dir := SocketDir()
	fd, err := unix.Open(dir, unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if st.Uid != uint32(os.Getuid()) || st.Mode&077 != 0 {
		return fmt.Errorf("session directory must be owned by you and private (0700): %s", dir)
	}
	return nil
}

// SessionInfo holds information about an active session.
type SessionInfo struct {
	Name string
	Pid  int
	Sock string
}

// ListSessions returns all active sessions. Stale sockets are cleaned up.
func ListSessions() ([]SessionInfo, error) {
	dir := SocketDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	if err := validateSocketDir(); err != nil {
		return nil, err
	}
	var sessions []SessionInfo
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".sock") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".sock")
		pid := runningServer(name)
		if pid == 0 {
			continue
		}

		sessions = append(sessions, SessionInfo{
			Name: name,
			Pid:  pid,
			Sock: filepath.Join(dir, e.Name()),
		})
	}
	return sessions, nil
}

// SessionExists checks if a named session is running.
func SessionExists(name string) bool {
	return validateSocketDir() == nil && runningServer(name) > 0
}

// KillSession asks the server of a named session to end and returns its pid.
func KillSession(name string) (int, error) {
	pid := serverPid(name)
	if pid == 0 {
		return 0, fmt.Errorf("session %q not found", name)
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		return 0, fmt.Errorf("cannot kill session %q (pid %d): %w", name, pid, err)
	}
	return pid, nil
}

// runningServer returns the pid of a session's server, or 0 if the session is
// not running. It removes what a killed server has left behind.
func runningServer(name string) int {
	sockPath, pidPath := SocketPath(name), PidPath(name)
	if pid := serverPid(name); pid > 0 && socketPresent(sockPath) {
		return pid
	}
	// A socket without a pid file may belong to a server that is just starting.
	stale := func() bool { return readPid(pidPath) > 0 && serverPid(name) == 0 }
	if stale() {
		fileutil.WithLock(sockPath, func() error {
			if stale() { // unless a new server has taken over meanwhile
				os.Remove(sockPath)
				os.Remove(ControlPath(name))
				os.Remove(pidPath)
			}
			return nil
		})
	}
	return 0
}

// serverPid returns the pid of a session's server, or 0 if it is not running.
// After a hard kill the pid in the file may belong to any other process.
func serverPid(name string) int {
	pid := readPid(PidPath(name))
	if pid <= 0 || !processAlive(pid) || !mayServe(processArgs(pid), name) {
		return 0
	}
	return pid
}

// mayServe reports whether a process with these arguments can be the server of
// a session, which runs as "termdesk --server NAME", after a restart in place
// followed by "--resume FILE". Only arguments that certainly belong to something
// else rule it out.
func mayServe(args, name string) bool {
	if args == "" {
		return true // unreadable
	}
	_, other, found := strings.Cut(args+" ", " --server ")
	if !found {
		return false
	}
	other = cmp.Or(resumeArgs.ReplaceAllString(strings.TrimSpace(other), ""), DefaultSession)
	clean := sanitizeSessionName(other)
	return clean == sanitizeSessionName(name) || clean != other
}

var resumeArgs = regexp.MustCompile(` --resume .*/restart-\d+$`)

// processArgs returns the command line of a process, or "" if it is unknown.
func processArgs(pid int) string {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return psArgs(pid) // macOS has no /proc
	}
	return strings.TrimSpace(strings.ReplaceAll(string(data), "\x00", " "))
}

func psArgs(pid int) string {
	// Without -ww, ps cuts the line off at the width of the terminal.
	out, _ := exec.Command("ps", "-ww", "-o", "args=", "-p", strconv.Itoa(pid)).Output()
	return strings.TrimSpace(string(out))
}

func readPid(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0
	}
	return pid
}

func processAlive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

// stillRuns tells whether a session goes on whose connection has just been closed. A
// killed server can be gone at any moment. SessionExists notices that, so it comes last.
func stillRuns(name string) bool {
	return !killed(name) && SessionExists(name)
}

// killed reports whether the server of a session has just been killed: its parent has not
// noticed yet, and its files are still there. For a moment that can also be true during a
// restart in place, so it is no reason to remove them.
func killed(name string) bool {
	stat, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", serverPid(name)))
	return exiting(string(stat))
}

// exiting reads the flags in the /proc/PID/stat of a process. Unlike the state "Z" they
// tell that it ends before its files are closed.
func exiting(stat string) bool {
	const flagExiting = 4 // PF_EXITING of Linux
	// The name of the program comes before the state, and can contain anything.
	fields := strings.Fields(stat[strings.LastIndexByte(stat, ')')+1:])
	if len(fields) < 7 {
		return false
	}
	flags, _ := strconv.ParseUint(fields[6], 10, 64)
	return flags&flagExiting != 0
}

func socketAlive(path string) bool { return socketPresent(path) }

// ProjectSessionName includes the canonical path so equal basenames do not collide.
func ProjectSessionName(path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	sum := sha256.Sum256([]byte(path))
	id := fmt.Sprintf("-%x", sum[:6])
	base := sanitizeSessionName(filepath.Base(path))
	// Cut off more only if there is no room (macOS): names that fit must not
	// change, their sessions may be running.
	room := maxSocketPath - len(SocketPath(id))
	return base[:min(len(base), 32, max(room, 1))] + id
}
func socketPresent(path string) bool {
	st, err := os.Lstat(path)
	return err == nil && st.Mode()&os.ModeSocket != 0
}
