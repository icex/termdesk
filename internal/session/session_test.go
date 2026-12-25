package session

import (
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// shortTempDir creates a short temp directory under /tmp suitable for Unix
// sockets. macOS limits socket paths to ~104 bytes, and t.TempDir() paths
// (e.g. /var/folders/.../TestName.../001/) often exceed that.
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "td-")
	if err != nil {
		t.Fatalf("shortTempDir: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// TestMain lets the test binary stand in for a session server, which is
// recognized by its arguments, and for a client. The server ends with the test
// that started it at the latest, when its standard input is closed.
// The processes of a testSession are real ones.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		if arg := os.Args[1]; os.Getenv(logVar) != "" && !strings.HasPrefix(arg, "-test.") {
			if err := standIn(os.Args); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			return
		}
		switch os.Args[1] {
		case "--server":
			io.Copy(io.Discard, os.Stdin)
			return
		case "--attach":
			if err := Attach(os.Args[2], startForTest()); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			return
		}
	}

	// Keep away from the user's sessions and settings.
	dir, err := os.MkdirTemp("", "termdesk-test-*")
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

// serverProcess starts a process with the arguments of a session server.
func serverProcess(t *testing.T, name string) int {
	t.Helper()
	cmd := exec.Command(os.Args[0], "--server", name)
	if _, err := cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})
	return cmd.Process.Pid
}

// writeSessionFiles creates the socket of a session that nobody listens on
// and, unless pid is 0, its pid file.
func writeSessionFiles(t *testing.T, name string, pid int) {
	t.Helper()
	if err := EnsureSocketDir(); err != nil {
		t.Fatal(err)
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: SocketPath(name), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	ln.Close()
	if pid != 0 {
		if err := os.WriteFile(PidPath(name), []byte(strconv.Itoa(pid)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSocketDir(t *testing.T) {
	dir := SocketDir()
	if dir == "" {
		t.Error("SocketDir returned empty string")
	}
}

func TestSocketDirTMPDIR(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("TMPDIR", tmp)
	t.Setenv("PREFIX", "")

	dir := SocketDir()
	want := filepath.Join(tmp, fmt.Sprintf("termdesk-%d", os.Getuid()))
	if dir != want {
		t.Fatalf("SocketDir=%q want %q", dir, want)
	}
}

func TestSocketDirPREFIX(t *testing.T) {
	prefix := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("TMPDIR", "")
	t.Setenv("PREFIX", prefix)

	dir := SocketDir()
	want := filepath.Join(prefix, "var", "run", "termdesk")
	if dir != want {
		t.Fatalf("SocketDir=%q want %q", dir, want)
	}
}

func TestSocketDirHomeFallback(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("TMPDIR", "")
	t.Setenv("PREFIX", "")

	dir := SocketDir()
	home, err := os.UserHomeDir()
	if err != nil {
		// If UserHomeDir fails, we should get the /tmp fallback.
		want := fmt.Sprintf("/tmp/termdesk-%d", os.Getuid())
		if dir != want {
			t.Fatalf("SocketDir=%q want %q", dir, want)
		}
		return
	}
	want := filepath.Join(home, ".cache", "termdesk")
	if dir != want {
		t.Fatalf("SocketDir=%q want %q", dir, want)
	}
}

func TestSocketPath(t *testing.T) {
	path := SocketPath("test")
	if filepath.Ext(path) != ".sock" {
		t.Errorf("SocketPath = %q, want .sock extension", path)
	}
}

func TestPidPath(t *testing.T) {
	path := PidPath("test")
	if filepath.Ext(path) != ".pid" {
		t.Errorf("PidPath = %q, want .pid extension", path)
	}
}

func TestEnsureSocketDir(t *testing.T) {
	// Use a temp dir to avoid polluting the real socket dir
	tmp := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", tmp)

	if err := EnsureSocketDir(); err != nil {
		t.Fatalf("EnsureSocketDir: %v", err)
	}

	dir := SocketDir()
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("socket dir not created: %v", err)
	}
	if !info.IsDir() {
		t.Error("socket dir is not a directory")
	}
}

func TestSessionExistsNone(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())

	if SessionExists("nonexistent") {
		t.Error("SessionExists returned true for nonexistent session")
	}
}

func TestListSessionsEmpty(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())

	sessions, err := ListSessions()
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(sessions) != 0 {
		t.Errorf("expected 0 sessions, got %d", len(sessions))
	}
}

func TestListSessionsNonExistentDir(t *testing.T) {
	// Point to a directory that does not exist at all.
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(t.TempDir(), "nonexistent"))

	sessions, err := ListSessions()
	if err != nil {
		t.Fatalf("ListSessions should return nil error for missing dir: %v", err)
	}
	if len(sessions) != 0 {
		t.Errorf("expected 0 sessions, got %d", len(sessions))
	}
}

func TestListSessionsWithActiveSessions(t *testing.T) {
	tmp := shortTempDir(t)
	sockDir := filepath.Join(tmp, "termdesk")
	os.MkdirAll(sockDir, 0o700)

	t.Setenv("XDG_RUNTIME_DIR", tmp)

	// Create a live Unix socket listener to simulate an active session.
	sockPath := filepath.Join(sockDir, "mysession.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	defer ln.Close()

	pid := serverProcess(t, "mysession")
	pidPath := filepath.Join(sockDir, "mysession.pid")
	os.WriteFile(pidPath, []byte(strconv.Itoa(pid)), 0o600)

	sessions, err := ListSessions()
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(sessions) != 1 {
		t.Fatalf("expected 1 session, got %d", len(sessions))
	}
	if sessions[0].Name != "mysession" {
		t.Errorf("session name = %q, want %q", sessions[0].Name, "mysession")
	}
	if sessions[0].Pid != pid {
		t.Errorf("session pid = %d, want %d", sessions[0].Pid, pid)
	}
	if sessions[0].Sock != sockPath {
		t.Errorf("session sock = %q, want %q", sessions[0].Sock, sockPath)
	}
}

func TestListSessionsSkipsNonSockFiles(t *testing.T) {
	tmp := t.TempDir()
	sockDir := filepath.Join(tmp, "termdesk")
	os.MkdirAll(sockDir, 0o700)

	t.Setenv("XDG_RUNTIME_DIR", tmp)

	// Create a non-.sock file; it should be ignored.
	os.WriteFile(filepath.Join(sockDir, "readme.txt"), []byte("hi"), 0o600)
	os.WriteFile(filepath.Join(sockDir, "test.pid"), []byte("123"), 0o600)

	sessions, err := ListSessions()
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(sessions) != 0 {
		t.Errorf("expected 0 sessions, got %d", len(sessions))
	}
}

func TestListSessionsCleansStaleDeadProcess(t *testing.T) {
	tmp := t.TempDir()
	sockDir := filepath.Join(tmp, "termdesk")
	os.MkdirAll(sockDir, 0o700)

	t.Setenv("XDG_RUNTIME_DIR", tmp)

	// Create a .sock file and .pid file with a dead PID.
	sockPath := filepath.Join(sockDir, "stale.sock")
	pidPath := filepath.Join(sockDir, "stale.pid")
	os.WriteFile(sockPath, []byte{}, 0o600)
	os.WriteFile(pidPath, []byte("999999999"), 0o600)

	sessions, err := ListSessions()
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(sessions) != 0 {
		t.Errorf("expected 0 sessions after stale cleanup, got %d", len(sessions))
	}

	// Verify the stale files were cleaned up.
	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Error("stale .sock file should have been removed")
	}
	if _, err := os.Stat(pidPath); !os.IsNotExist(err) {
		t.Error("stale .pid file should have been removed")
	}
}

func TestListSessionsCleansStaleDeadSocket(t *testing.T) {
	tmp := t.TempDir()
	sockDir := filepath.Join(tmp, "termdesk")
	os.MkdirAll(sockDir, 0o700)

	t.Setenv("XDG_RUNTIME_DIR", tmp)

	// A socket path that is not a socket, with the pid of a dead process.
	sockPath := filepath.Join(sockDir, "dead.sock")
	os.WriteFile(sockPath, []byte{}, 0o600)
	os.WriteFile(filepath.Join(sockDir, "dead.pid"), []byte("999999999"), 0o600)

	sessions, err := ListSessions()
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(sessions) != 0 {
		t.Errorf("expected 0 sessions, got %d", len(sessions))
	}

	// The fake .sock should have been cleaned up.
	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Error("dead .sock file should have been removed")
	}
}

func TestSessionExistsActive(t *testing.T) {
	tmp := shortTempDir(t)
	sockDir := filepath.Join(tmp, "termdesk")
	os.MkdirAll(sockDir, 0o700)

	t.Setenv("XDG_RUNTIME_DIR", tmp)

	// Set up a live socket and PID file.
	sockPath := filepath.Join(sockDir, "active.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	defer ln.Close()

	pidPath := filepath.Join(sockDir, "active.pid")
	os.WriteFile(pidPath, []byte(strconv.Itoa(serverProcess(t, "active"))), 0o600)

	if !SessionExists("active") {
		t.Error("SessionExists should return true for an active session")
	}
}

func TestReadPidValid(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "test.pid")
	os.WriteFile(path, []byte("12345\n"), 0o600)

	pid := readPid(path)
	if pid != 12345 {
		t.Errorf("readPid = %d, want 12345", pid)
	}
}

func TestReadPidMissingFile(t *testing.T) {
	pid := readPid("/nonexistent/path/test.pid")
	if pid != 0 {
		t.Errorf("readPid for missing file = %d, want 0", pid)
	}
}

func TestReadPidInvalidContent(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "bad.pid")
	os.WriteFile(path, []byte("not-a-number"), 0o600)

	pid := readPid(path)
	if pid != 0 {
		t.Errorf("readPid for invalid content = %d, want 0", pid)
	}
}

func TestReadPidWithWhitespace(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "ws.pid")
	os.WriteFile(path, []byte("  42  \n"), 0o600)

	pid := readPid(path)
	if pid != 42 {
		t.Errorf("readPid with whitespace = %d, want 42", pid)
	}
}

func TestProcessAliveCurrentProcess(t *testing.T) {
	if !processAlive(os.Getpid()) {
		t.Error("processAlive should return true for the current process")
	}
}

func TestProcessAliveDeadPid(t *testing.T) {
	// PID 999999999 is almost certainly not a running process.
	if processAlive(999999999) {
		t.Error("processAlive should return false for a non-existent PID")
	}
}

func TestSocketAliveWithListener(t *testing.T) {
	tmp := shortTempDir(t)
	sockPath := filepath.Join(tmp, "test.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	defer ln.Close()

	if !socketAlive(sockPath) {
		t.Error("socketAlive should return true for an active listener")
	}
}

func TestSocketAliveNoListener(t *testing.T) {
	tmp := t.TempDir()
	sockPath := filepath.Join(tmp, "dead.sock")
	// Create a regular file, not a real socket.
	os.WriteFile(sockPath, []byte{}, 0o600)

	if socketAlive(sockPath) {
		t.Error("socketAlive should return false for a non-listening path")
	}
}

func TestSocketAliveNonExistentPath(t *testing.T) {
	if socketAlive("/nonexistent/path/test.sock") {
		t.Error("socketAlive should return false for a non-existent path")
	}
}

func TestDefaultSessionConstant(t *testing.T) {
	if DefaultSession != "default" {
		t.Errorf("DefaultSession = %q, want %q", DefaultSession, "default")
	}
}

func TestSocketDirXDGRuntime(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", tmp)

	dir := SocketDir()
	want := filepath.Join(tmp, "termdesk")
	if dir != want {
		t.Fatalf("SocketDir=%q want %q", dir, want)
	}
}

func TestSocketPathContainsName(t *testing.T) {
	path := SocketPath("mysession")
	base := filepath.Base(path)
	if base != "mysession.sock" {
		t.Errorf("SocketPath base = %q, want %q", base, "mysession.sock")
	}
}

func TestPidPathContainsName(t *testing.T) {
	path := PidPath("mysession")
	base := filepath.Base(path)
	if base != "mysession.pid" {
		t.Errorf("PidPath base = %q, want %q", base, "mysession.pid")
	}
}

func TestSessionExistsCleansStaleSocket(t *testing.T) {
	tmp := t.TempDir()
	sockDir := filepath.Join(tmp, "termdesk")
	os.MkdirAll(sockDir, 0o700)

	t.Setenv("XDG_RUNTIME_DIR", tmp)

	// Create stale sock and pid files.
	sockPath := filepath.Join(sockDir, "stale.sock")
	pidPath := filepath.Join(sockDir, "stale.pid")
	os.WriteFile(sockPath, []byte{}, 0o600)
	os.WriteFile(pidPath, []byte("999999999"), 0o600)

	if SessionExists("stale") {
		t.Error("SessionExists should return false for stale session")
	}

	// Verify files were cleaned up.
	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Error("stale .sock should have been removed by SessionExists")
	}
	if _, err := os.Stat(pidPath); !os.IsNotExist(err) {
		t.Error("stale .pid should have been removed by SessionExists")
	}
}

// After a hard kill the files stay, and any process may get the pid later.
func TestReusedPidIsNotTheSession(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", shortTempDir(t))
	other := exec.Command("sleep", "60")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() {
		other.Wait()
		close(exited)
	}()
	defer other.Process.Kill()

	writeSessionFiles(t, "work", other.Process.Pid)
	if pid, err := KillSession("work"); err == nil {
		t.Errorf("killed pid %d, which is not the session", pid)
	}
	select {
	case <-exited:
		t.Error("killing the session ended an unrelated process")
	case <-time.After(200 * time.Millisecond):
	}

	if SessionExists("work") {
		t.Error("unrelated process taken for the session")
	}
	writeSessionFiles(t, "work", other.Process.Pid)
	if sessions, err := ListSessions(); err != nil || len(sessions) != 0 {
		t.Errorf("ListSessions = %v, %v, want none", sessions, err)
	}
	writeSessionFiles(t, "work", other.Process.Pid)
	srv, err := NewServer("work", 80, 24, ServerOptions{AppCommand: "/bin/cat"})
	if err != nil {
		t.Fatalf("cannot start the session again: %v", err)
	}
	srv.proc.Kill()
	srv.cleanup()
}

func TestKillSessionEndsItsServer(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", shortTempDir(t))
	want := serverProcess(t, "my work")
	// Kill does not need the socket: it is the way out if that is gone.
	EnsureSocketDir()
	os.WriteFile(PidPath("my work"), []byte(strconv.Itoa(want)), 0o600)
	if pid, err := KillSession("my work"); err != nil || pid != want {
		t.Fatalf("KillSession = %d, %v, want %d", pid, err, want)
	}
}

func TestMayServe(t *testing.T) {
	tests := []struct {
		args, name string
		want       bool
	}{
		{"/usr/local/bin/termdesk --server work", "work", true},
		{"/home/me/my --server tools/td-old --server work", "work", true},
		{"termdesk --server my work", "mywork", true}, // files use the sanitized name
		{"termdesk --server", DefaultSession, true},
		{"", "work", true}, // unreadable
		// Not what termdesk passes, but not proof of another session either.
		{"termdesk --server work --log-level debug", "work", true},
		{`termdesk --server gr\M-C\M-6\M-C\M^_e`, "gre", true}, // ps in the C locale

		{"termdesk --server other", "work", false},
		{"termdesk --server", "work", false},
		{"termdesk --app", "work", false},
		{"proxy --server-port 80", "work", false},

		// After a restart in place.
		{"termdesk --server work --resume /run/user/1000/termdesk/restart-123", "work", true},
		{"termdesk --server work --resume /tmp/my dir/restart-123", "work", true},
		{"termdesk --server my work --resume /tmp/restart-123", "mywork", true},
		{"termdesk --server work --resume /run/user/1000/termdesk/restart-123", "other", false},
		{"termdesk --server my --resume work", "my--resumework", true},
		{"sleep 60", "work", false},
	}
	for _, tt := range tests {
		if got := mayServe(tt.args, tt.name); got != tt.want {
			t.Errorf("mayServe(%q, %q) = %v, want %v", tt.args, tt.name, got, tt.want)
		}
	}
}

// Systems without /proc ask ps, which must not cut long lines off.
// The files of a process are closed before it is a zombie.
func TestExiting(t *testing.T) {
	for stat, want := range map[string]bool{
		"2566707 (termdesk) S 1 2566707 2566707 0 -1 4194304 138 0 0":        false,
		"2566707 (termdesk) R 1 2566707 2566707 0 -1 4194564 138 0 0":        true,
		"2566707 (termdesk) Z 1 2566707 2566707 0 -1 4227084 138 0 0":        true,
		"2566707 (a) Z 1 1 1 0 -1 4) S 1 2566707 2566707 0 -1 4194304 138 0": false,
		"":           false, // it is gone, or this is not Linux
		"2566707 (t": false,
	} {
		if exiting(stat) != want {
			t.Errorf("%q: got %v", stat, !want)
		}
	}
	stat, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		t.Skip(err)
	}
	if exiting(string(stat)) {
		t.Errorf("this process is not exiting: %s", stat)
	}
	server := exec.Command(os.Args[0], "--server", "work")
	if err := server.Start(); err != nil { // it ends at once, and nobody waits for it yet
		t.Fatal(err)
	}
	defer server.Wait()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		stat, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", server.Process.Pid))
		if exiting(string(stat)) {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("this process has ended: %s", stat)
		}
	}
}

// The connection of a server that is killed ends before its process is gone, and its parent
// can clean up at any moment.
func TestKilledServerDoesNotRun(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", shortTempDir(t))
	missed := 0
	for range 100 {
		connection, serverEnd, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		stdin, stdinEnd, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		// Not a child of the test, which would have to clean up.
		start := exec.Command("/bin/sh", "-c", `"$0" --server work <&3 >&4 3<&- 4>&- & echo $!`, os.Args[0])
		start.ExtraFiles = []*os.File{stdin, serverEnd}
		start.Stderr = os.Stderr
		out, err := start.Output()
		if err != nil {
			t.Fatal(err)
		}
		stdin.Close()
		serverEnd.Close()
		pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
		if err != nil {
			t.Fatal(err)
		}
		for !strings.Contains(processArgs(pid), "--server") {
			time.Sleep(time.Millisecond)
		}
		writeSessionFiles(t, "work", pid)
		time.Sleep(5 * time.Millisecond) // it has all its threads by then
		if !stillRuns("work") {
			t.Fatal("a server that runs passes for killed")
		}
		syscall.Kill(pid, syscall.SIGKILL)
		connection.Read(make([]byte, 1))
		if stillRuns("work") {
			missed++
		}
		connection.Close()
		stdinEnd.Close()
		os.Remove(SocketPath("work"))
	}
	if missed > 0 {
		t.Errorf("%d of 100 killed servers seem to run", missed)
	}
}

func TestProcessArgsFromPs(t *testing.T) {
	if _, err := exec.LookPath("ps"); err != nil {
		t.Skip("ps is not installed")
	}
	t.Setenv("COLUMNS", "20")
	name := strings.Repeat("long-name-", 30)
	pid := serverProcess(t, name)
	want := os.Args[0] + " --server " + name
	if got := psArgs(pid); got != want {
		t.Errorf("psArgs = %q, want %q", got, want)
	}
	if got := processArgs(pid); got != want {
		t.Errorf("processArgs = %q, want %q", got, want)
	}
}

// A server listens before it writes its pid file. Looking for it in between
// must not take its socket away.
func TestStartingServerKeepsItsSocket(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", shortTempDir(t))
	writeSessionFiles(t, "new", 0)
	if SessionExists("new") {
		t.Error("session without a pid file reported as running")
	}
	if sessions, err := ListSessions(); err != nil || len(sessions) != 0 {
		t.Errorf("ListSessions = %v, %v, want none", sessions, err)
	}
	if !socketPresent(SocketPath("new")) {
		t.Error("the socket of a starting server was removed")
	}
}

// The pid file of a server that has lost its socket is still needed to end it.
func TestServerWithoutSocketKeepsItsPidFile(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", shortTempDir(t))
	pid := serverProcess(t, "lost")
	writeSessionFiles(t, "lost", pid)
	os.Remove(SocketPath("lost"))
	if SessionExists("lost") {
		t.Error("session without a socket reported as running")
	}
	if got := readPid(PidPath("lost")); got != pid {
		t.Errorf("pid file now has %d, want %d", got, pid)
	}
}

func TestSessionExistsNoPidFile(t *testing.T) {
	tmp := t.TempDir()
	sockDir := filepath.Join(tmp, "termdesk")
	os.MkdirAll(sockDir, 0o700)

	t.Setenv("XDG_RUNTIME_DIR", tmp)

	// Create socket file without pid file.
	sockPath := filepath.Join(sockDir, "nopid.sock")
	os.WriteFile(sockPath, []byte{}, 0o600)

	// pid=0, processAlive(0) returns false (signal to pid 0 sends to all processes in group,
	// but on most systems Kill(0,0) returns an error for non-existent process).
	// SessionExists should return false and clean up.
	result := SessionExists("nopid")
	if result {
		t.Error("SessionExists should return false without valid PID")
	}
}

func TestListSessionsMultipleSessions(t *testing.T) {
	tmp := shortTempDir(t)
	sockDir := filepath.Join(tmp, "termdesk")
	os.MkdirAll(sockDir, 0o700)

	t.Setenv("XDG_RUNTIME_DIR", tmp)

	// Create two active sessions.
	names := []string{"session-a", "session-b"}
	var listeners []net.Listener
	for _, name := range names {
		sockPath := filepath.Join(sockDir, name+".sock")
		ln, err := net.Listen("unix", sockPath)
		if err != nil {
			t.Fatalf("net.Listen %s: %v", name, err)
		}
		listeners = append(listeners, ln)

		pidPath := filepath.Join(sockDir, name+".pid")
		os.WriteFile(pidPath, []byte(strconv.Itoa(serverProcess(t, name))), 0o600)
	}
	defer func() {
		for _, ln := range listeners {
			ln.Close()
		}
	}()

	sessions, err := ListSessions()
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(sessions) != 2 {
		t.Fatalf("expected 2 sessions, got %d", len(sessions))
	}

	// Check both sessions are present (order not guaranteed by ReadDir).
	nameSet := make(map[string]bool)
	for _, s := range sessions {
		nameSet[s.Name] = true
	}
	for _, name := range names {
		if !nameSet[name] {
			t.Errorf("session %q not found in list", name)
		}
	}
}

func TestListSessionsMixedStaleAndActive(t *testing.T) {
	tmp := shortTempDir(t)
	sockDir := filepath.Join(tmp, "termdesk")
	os.MkdirAll(sockDir, 0o700)

	t.Setenv("XDG_RUNTIME_DIR", tmp)

	// One active session.
	activeSock := filepath.Join(sockDir, "active.sock")
	ln, err := net.Listen("unix", activeSock)
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	defer ln.Close()
	os.WriteFile(filepath.Join(sockDir, "active.pid"), []byte(strconv.Itoa(serverProcess(t, "active"))), 0o600)

	// One stale session (dead process).
	staleSock := filepath.Join(sockDir, "stale.sock")
	os.WriteFile(staleSock, []byte{}, 0o600)
	os.WriteFile(filepath.Join(sockDir, "stale.pid"), []byte("999999999"), 0o600)

	sessions, err := ListSessions()
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(sessions) != 1 {
		t.Fatalf("expected 1 session (only active), got %d", len(sessions))
	}
	if sessions[0].Name != "active" {
		t.Errorf("session name = %q, want %q", sessions[0].Name, "active")
	}

	// Verify stale files were cleaned up.
	if _, err := os.Stat(staleSock); !os.IsNotExist(err) {
		t.Error("stale sock should be cleaned up")
	}
}

func TestEnsureSocketDirIdempotent(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", tmp)

	// Call twice; should not fail the second time.
	if err := EnsureSocketDir(); err != nil {
		t.Fatalf("first EnsureSocketDir: %v", err)
	}
	if err := EnsureSocketDir(); err != nil {
		t.Fatalf("second EnsureSocketDir: %v", err)
	}
}

func TestReadPidEmptyFile(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "empty.pid")
	os.WriteFile(path, []byte(""), 0o600)

	pid := readPid(path)
	if pid != 0 {
		t.Errorf("readPid for empty file = %d, want 0", pid)
	}
}

func TestReadPidNegativeNumber(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "neg.pid")
	os.WriteFile(path, []byte("-1"), 0o600)

	pid := readPid(path)
	if pid != -1 {
		t.Logf("readPid for -1 = %d (negative PIDs are valid in Atoi)", pid)
	}
}

func TestProcessAlivePid1(t *testing.T) {
	// PID 1 (init/systemd) should always be alive on Linux.
	if !processAlive(1) {
		t.Log("processAlive(1) returned false (may happen in some containers)")
	}
}

func TestSessionInfoStruct(t *testing.T) {
	info := SessionInfo{
		Name: "test",
		Pid:  12345,
		Sock: "/tmp/test.sock",
	}
	if info.Name != "test" {
		t.Errorf("Name = %q, want %q", info.Name, "test")
	}
	if info.Pid != 12345 {
		t.Errorf("Pid = %d, want 12345", info.Pid)
	}
	if info.Sock != "/tmp/test.sock" {
		t.Errorf("Sock = %q, want %q", info.Sock, "/tmp/test.sock")
	}
}

func TestSanitizeSessionName(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"mysession", "mysession"},
		{"my-session", "my-session"},
		{"my_session", "my_session"},
		{"my.session", "my.session"},
		{"Session123", "Session123"},
		// Path traversal attempts — filepath.Base strips directory components
		{"../../etc/passwd", "passwd"},
		{"../../../tmp/evil", "evil"},
		{"/absolute/path", "path"},
		{"relative/path", "path"},
		// Special characters stripped
		{"session;rm -rf /", "sessionrm-rf"},
		{"session$(cmd)", "sessioncmd"},
		{"session`cmd`", "sessioncmd"},
		{"session name", "sessionname"},
		// Edge cases
		{"", DefaultSession},
		{".", DefaultSession},
		{"..", DefaultSession},
		{"...", "..."},
	}
	for _, tt := range tests {
		got := sanitizeSessionName(tt.input)
		if got != tt.want {
			t.Errorf("sanitizeSessionName(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

// longSocketDir makes the directory for sockets n bytes long.
func longSocketDir(t *testing.T, n int) {
	t.Helper()
	dir := shortTempDir(t)
	dir = filepath.Join(dir, strings.Repeat("d", n-len(dir)-len("//termdesk")))
	t.Setenv("XDG_RUNTIME_DIR", dir)
	if err := EnsureSocketDir(); err != nil {
		t.Fatal(err)
	}
	if got := len(SocketDir()); got != n {
		t.Fatalf("socket directory has %d bytes, want %d", got, n)
	}
}

// macOS has long directories for temporary files, and a project directory may
// have any name.
func TestProjectSessionNamesFitIntoSocketPath(t *testing.T) {
	for _, dirLen := range []int{40, maxSocketPath - 51, maxSocketPath - 50, maxSocketPath - 42, maxSocketPath - 20} {
		longSocketDir(t, dirLen)
		for _, baseLen := range []int{1, 12, 23, 24, 31, 32, 60} {
			parent, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			project := filepath.Join(parent, strings.Repeat("p", baseLen))
			name := ProjectSessionName(project)
			ln, err := net.Listen("unix", SocketPath(name))
			if err != nil {
				t.Errorf("%d byte directory, %d byte project: %v", dirLen, baseLen, err)
				continue
			}
			ln.Close()

			// Sessions that could already start must keep their name.
			sum := sha256.Sum256([]byte(project))
			before := fmt.Sprintf("%.32s-%x", filepath.Base(project), sum[:6])
			if len(SocketPath(before)) <= maxSocketPath && name != before {
				t.Errorf("session %q is now called %q", before, name)
			}
			if !strings.HasSuffix(name, fmt.Sprintf("-%x", sum[:6])) {
				t.Errorf("name %q lost the part that tells projects apart", name)
			}
		}
	}
}

func TestSessionNameTooLongForSocket(t *testing.T) {
	longSocketDir(t, 60)
	fits := strings.Repeat("n", maxSocketPath-60-len("/.sock"))
	if err := CheckName(fits); err != nil {
		t.Errorf("name that fits refused: %v", err)
	}
	ln, err := net.Listen("unix", SocketPath(fits))
	if err != nil {
		t.Fatalf("longest name cannot be used: %v", err)
	}
	ln.Close()

	for what, err := range map[string]error{"CheckName": CheckName(fits + "n"), "Attach": Attach(fits+"n", nil)} {
		if err == nil || !strings.Contains(err.Error(), "too long") {
			t.Errorf("%s = %v, want an error that says the name is too long", what, err)
		}
	}
}

func TestSocketPathSanitizesTraversal(t *testing.T) {
	path := SocketPath("../../evil")
	base := filepath.Base(path)
	if base != "evil.sock" {
		t.Errorf("SocketPath base = %q, want %q", base, "evil.sock")
	}
	// Verify the path stays within the socket directory
	dir := filepath.Dir(path)
	if dir != SocketDir() {
		t.Errorf("SocketPath directory = %q, want %q", dir, SocketDir())
	}
}

func TestPidPathSanitizesTraversal(t *testing.T) {
	path := PidPath("../../evil")
	base := filepath.Base(path)
	if base != "evil.pid" {
		t.Errorf("PidPath base = %q, want %q", base, "evil.pid")
	}
	dir := filepath.Dir(path)
	if dir != SocketDir() {
		t.Errorf("PidPath directory = %q, want %q", dir, SocketDir())
	}
}

func TestSocketDirFallbackTmp(t *testing.T) {
	// Clear all env vars that SocketDir checks, including HOME to force
	// UserHomeDir to fail, so we hit the /tmp/termdesk-UID fallback.
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("TMPDIR", "")
	t.Setenv("PREFIX", "")
	t.Setenv("HOME", "")

	dir := SocketDir()
	want := fmt.Sprintf("/tmp/termdesk-%d", os.Getuid())
	if dir != want {
		t.Fatalf("SocketDir fallback = %q, want %q", dir, want)
	}
}
