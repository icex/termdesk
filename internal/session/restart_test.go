package session

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/charmbracelet/x/term"
	"golang.org/x/sys/unix"

	"github.com/icex/termdesk/internal/clientenv"
	"github.com/icex/termdesk/internal/handover"
)

// logVar names the file in which the processes of a testSession leave notes.
const logVar = "TERMDESK_TEST_LOG"

const appTimeoutVar = "TERMDESK_TEST_APP_TIMEOUT"

func note(format string, args ...any) {
	if f, err := os.OpenFile(os.Getenv(logVar), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		fmt.Fprintf(f, format+"\n", args...)
		f.Close()
	}
}

// standIn does what termdesk does with these arguments. The name of the program
// says which build it is.
func standIn(args []string) error {
	build := filepath.Base(args[0])
	switch args[1] {
	case "--check-handover":
		if build == "too-old" {
			return errors.New("cannot read this")
		}
		if _, err := handover.Peek(args[2]); err != nil {
			return err
		}
		fmt.Print(handover.Accepted)
	case "--server":
		go func() {
			io.Copy(io.Discard, os.Stdin) // until the test ends, however it does
			os.Exit(1)
		}()
		if d, err := time.ParseDuration(os.Getenv(appTimeoutVar)); err == nil {
			appTimeout = d
		}
		s, err := func() (*Server, error) {
			if len(args) > 3 {
				return ResumeServer(args[2], args[4])
			}
			return NewServer(args[2], 80, 24, ServerOptions{AppCommand: args[0], AppArgs: []string{"--app"}})
		}()
		if err != nil {
			return err
		}
		return s.Run()
	case "--app":
		return standInApp(build, len(args) > 2)
	default:
		if len(args) > 3 {
			return ResumeClient(args[2], args[4])
		}
		return Attach(args[2], nil)
	}
	return nil
}

// standInApp notes the keys that it gets, and ends at a q.
func standInApp(build string, resumed bool) error {
	if _, err := term.MakeRaw(os.Stdin.Fd()); err != nil {
		return err
	}
	if !resumed {
		fmt.Print(firstFrame + focusTerminal)
	}
	if build == "vanishing" {
		os.Remove(os.Args[0])
	}
	ended := make(chan struct{}, 1)
	if build != "silent" {
		go AwaitRestart(func(binary string, ready func() error) error {
			next := filepath.Base(binary)
			note("asked for %s", next)
			switch next {
			case "unwanted":
				return errors.New("Terminal 2: output is still being processed")
			case "slow":
				for !strings.Contains(notes(), "second request") {
					time.Sleep(time.Millisecond)
				}
			}
			if err := ready(); err != nil {
				return err
			}
			<-ended
			return handover.Exec(binary, []string{"--app", "--resume", "-"}, nil)
		})
	}
	note("app %d %s", os.Getpid(), build)
	input, buf := "", make([]byte, 4096) // like the real one, it reads ahead
	for {
		n, err := os.Stdin.Read(buf)
		if err != nil {
			return err
		}
		input += string(buf[:n])
		keys, end := input, 0
		for i := range min(len(input), len(inputEnd)) {
			if strings.HasSuffix(input, inputEnd[:i+1]) {
				keys, end = input[:len(input)-i-1], i+1
			}
		}
		input = input[len(keys):]
		for _, key := range []byte(keys) {
			note("key %c", key)
			fmt.Printf("[%s got %c]", build, key)
			if key == 'q' {
				return nil
			}
		}
		if end == len(inputEnd) {
			input = ""
			ended <- struct{}{}
		}
	}
}

func notes() string {
	data, _ := os.ReadFile(os.Getenv(logVar))
	return string(data)
}

// testSession is a session named "work" with processes of its own.
type testSession struct {
	t      *testing.T
	dir    string
	server *exec.Cmd
	ended  chan struct{}
	app    int // process ID
}

func startSession(t *testing.T) *testSession {
	t.Helper()
	s := &testSession{t: t, dir: shortTempDir(t), ended: make(chan struct{})}
	t.Setenv("XDG_RUNTIME_DIR", s.dir)
	t.Setenv(logVar, filepath.Join(s.dir, "log"))
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	if err := EnsureSocketDir(); err != nil {
		t.Fatal(err)
	}
	// An older version that cleans up after a killed server leaves this behind.
	if err := os.WriteFile(ControlPath("work"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s.server = exec.Command(s.build("first"), "--server", "work")
	var stderr bytes.Buffer
	s.server.Stderr = &stderr
	if _, err := s.server.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	if err := s.server.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		s.server.Wait()
		close(s.ended)
	}()
	t.Cleanup(func() {
		s.server.Process.Kill()
		<-s.ended
		if stderr.Len() > 0 {
			t.Errorf("the server says %q", stderr.String())
		}
	})
	s.app, _ = strconv.Atoi(s.waitNote(`app (\d+) first`)[1])
	for !SessionExists("work") {
		time.Sleep(time.Millisecond)
	}
	return s
}

// build returns the path of a build with this name.
func (s *testSession) build(name string) string {
	path := filepath.Join(s.dir, name)
	if err := os.Symlink(os.Args[0], path); err != nil && !errors.Is(err, os.ErrExist) {
		s.t.Fatal(err)
	}
	return path
}

func (s *testSession) waitNote(pattern string) []string {
	s.t.Helper()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(time.Millisecond) {
		if match := regexp.MustCompile(pattern + "\n").FindStringSubmatch(notes()); match != nil {
			return match
		}
		if time.Now().After(end) {
			s.t.Fatalf("waited in vain for %q in:\n%s", pattern, notes())
		}
	}
}

// restart lets another build go on, and checks that it does.
func (s *testSession) restart(name string) {
	s.t.Helper()
	before := strings.Count(notes(), "\n")
	if err := Restart("work", s.build(name)); err != nil {
		s.t.Fatalf("%v, notes:\n%s", err, notes())
	}
	if got, want := processArgs(s.server.Process.Pid), s.build(name)+" --server work --resume "; !strings.HasPrefix(got, want) {
		s.t.Errorf("the server runs as %q, want %q", got, want)
	}
	want := fmt.Sprintf("app %d %s", s.app, name)
	if new := strings.Split(notes(), "\n")[before:]; !slices.Contains(new, want) {
		s.t.Errorf("got %q, want %q", new, want)
	}
}

// connect attaches a client without a terminal and returns the modes it gets.
func (s *testSession) connect() (net.Conn, string) {
	s.t.Helper()
	conn, err := net.Dial("unix", SocketPath("work"))
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { conn.Close() })
	conn.SetDeadline(time.Now().Add(20 * time.Second))
	typ, modes, err := ReadMsg(conn)
	if err != nil || typ != MsgRedraw {
		s.t.Fatalf("no preamble: got %c %q, %v", typ, modes, err)
	}
	return conn, string(modes)
}

// attach attaches a client that has a terminal.
func (s *testSession) attach() *attachClient {
	s.t.Helper()
	c := startAttach(s.t, "work")
	s.waitAttached(c, 1)
	return c
}

// attached is what only a client that attaches gets, among other modes.
const attached = "\x1b[<1u\x1b[>1u"

// waitAttached waits until a client has been attached n times.
func (s *testSession) waitAttached(c *attachClient, n int) {
	s.t.Helper()
	for end := time.Now().Add(20 * time.Second); strings.Count(c.output(), attached) < n; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			s.t.Fatalf("not attached %d times: %q", n, c.output())
		}
	}
}

// quit ends the app and checks that the server ends as well.
func (s *testSession) quit() {
	s.t.Helper()
	conn, _ := s.connect()
	WriteMsg(conn, MsgInput, []byte("q"))
	select {
	case <-s.ended:
	case <-time.After(20 * time.Second):
		s.t.Fatal("the server is still there")
	}
	if state := s.server.ProcessState; !state.Success() {
		s.t.Errorf("the server ended with %v", state)
	}
	left, _ := filepath.Glob(filepath.Join(SocketDir(), "*"))
	left = slices.DeleteFunc(left, func(path string) bool { return strings.HasSuffix(path, ".lock") })
	if len(left) != 0 {
		s.t.Errorf("left behind: %q", left)
	}
}

func TestRestartKeepsAppAndSocket(t *testing.T) {
	s := startSession(t)
	inodes := func() (inodes [2]uint64) {
		for i, path := range []string{SocketPath("work"), ControlPath("work")} {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			inodes[i] = info.Sys().(*syscall.Stat_t).Ino
		}
		return inodes
	}
	number := regexp.MustCompile(`\d+`)
	open := func() (files []string) { // by the server and the app, on Linux
		for _, pid := range []int{s.server.Process.Pid, s.app} {
			links, _ := filepath.Glob(fmt.Sprintf("/proc/%d/fd/*", pid))
			for _, link := range links {
				// What has just been closed does not count, nor do the notes of the app.
				if file, err := os.Readlink(link); err == nil && file != os.Getenv(logVar) {
					files = append(files, number.ReplaceAllString(file, "N"))
				}
			}
		}
		slices.Sort(files)
		return files
	}
	waitOpen := func(same func(files []string) bool) []string {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); ; time.Sleep(time.Millisecond) {
			if files := open(); same(files) || runtime.GOOS != "linux" {
				return files
			} else if time.Now().After(end) {
				t.Fatalf("open are %q", files)
			}
		}
	}
	// Both ends of the connection between app and server, which has two listeners.
	want := waitOpen(func(files []string) bool {
		return len(files)-len(slices.DeleteFunc(slices.Clone(files), func(file string) bool { return file == "socket:[N]" })) == 4
	})
	before := inodes()
	for _, build := range []string{"second", "third", "first"} {
		s.restart(build)
		waitOpen(func(files []string) bool { return slices.Equal(files, want) })
		if after := inodes(); after != before {
			t.Errorf("other sockets: %v, before %v", after, before)
		}
		if list, err := ListSessions(); err != nil || len(list) != 1 || list[0].Name != "work" || list[0].Pid != s.server.Process.Pid {
			t.Errorf("sessions: %+v, %v", list, err)
		}
		conn, _ := s.connect()
		WriteMsg(conn, MsgInput, []byte("k"))
		readUntil(t, conn, "["+build+" got k]")
		conn.Close()
	}
	s.quit()
}

// An app that is started in a pane of a session must not pass for the app of it.
func TestOnlyTheAppIsAsked(t *testing.T) {
	s := startSession(t)
	t.Setenv(clientenv.PathVar, ClientEnvPath("work"))
	refused := make(chan struct{})
	go func() {
		defer close(refused)
		AwaitRestart(func(string, func() error) error { return errors.New("this is another process") })
	}()
	select {
	case <-refused:
	case <-time.After(5 * time.Second):
		t.Error("another process waits for a restart")
	}
	s.restart("second")
	s.quit()
}

func TestRestartRefusals(t *testing.T) {
	t.Run("no session", func(t *testing.T) {
		t.Setenv("XDG_RUNTIME_DIR", shortTempDir(t))
		if err := Restart("work", os.Args[0]); err == nil || err.Error() != `session "work" not found` {
			t.Errorf("got %v", err)
		}
	})
	t.Run("server of an older version", func(t *testing.T) {
		ln := listenAs(t, "work")
		c := startAttach(t, "work")
		conn := acceptTyping(t, ln, c)
		want := `session "work" was started by a version of termdesk that cannot restart in place; its programs keep running`
		refused := func(when string) {
			t.Helper()
			if err := Restart("work", os.Args[0]); err == nil || err.Error() != want {
				t.Errorf("%s: got %v", when, err)
			}
		}
		refused("no control socket")
		// A killed server of a newer version may have left one behind.
		stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: ControlPath("work"), Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		stale.SetUnlinkOnClose(false)
		stale.Close()
		refused("nobody listens")

		c.ptmx.Write([]byte("k"))
		if typ, key, err := ReadMsg(conn); err != nil || typ != MsgInput || string(key) != "k" {
			t.Errorf("the client is gone: %c %q %v", typ, key, err)
		}
	})
	t.Run("by the app or the build", func(t *testing.T) {
		s := startSession(t)
		conn, _ := s.connect()
		missing := filepath.Join(s.dir, "missing")
		for binary, want := range map[string]string{
			s.build("unwanted"): "Terminal 2: output is still being processed",
			s.build("too-old"):  s.build("too-old") + " cannot take over: cannot read this",
			missing:             "fork/exec " + missing + ": no such file or directory",
		} {
			if err := Restart("work", binary); err == nil || err.Error() != want {
				t.Errorf("%s: got %v, want %s", binary, err, want)
			}
		}
		if strings.Contains(notes(), "asked for too-old") {
			t.Error("the app is asked although the build cannot take over from the server")
		}
		WriteMsg(conn, MsgInput, []byte("k"))
		readUntil(t, conn, "[first got k]")
		s.restart("second") // there is nothing in the way
	})
	t.Run("in the meantime", func(t *testing.T) {
		s := startSession(t)
		first := make(chan error)
		go func() { first <- Restart("work", s.build("slow")) }()
		s.waitNote("asked for slow")
		if err := Restart("work", s.build("second")); err == nil || err.Error() != "restart already in progress" {
			t.Errorf("got %v", err)
		}
		note("second request")
		if err := <-first; err != nil {
			t.Error(err)
		}
	})
}

func TestClientFollowsRestart(t *testing.T) {
	s := startSession(t)
	c := s.attach()
	c.ptmx.Write([]byte("a"))
	s.waitNote("key a")
	s.restart("second")
	s.waitAttached(c, 2)
	c.ptmx.Write([]byte("b"))
	s.waitNote("key b")
	if got, want := processArgs(c.cmd.Process.Pid), s.build("second")+" attach work --resume "; !strings.HasPrefix(got, want) {
		t.Errorf("the client runs as %q, want %q", got, want)
	}
	for !strings.Contains(c.output(), "[second got b]") {
		time.Sleep(time.Millisecond)
	}
	c.ptmx.Write([]byte("q"))
	c.waitExit(t, `[session "work" ended]`)
}

// typeAlong types, points and pastes until stop is called, which returns all of it.
func (c *attachClient) typeAlong() (stop func() string) {
	parts := []string{"a", "b", "\r", "é", "漢", "\x1b[A", "\x1b[1;5C", "\x1b[<35;10;20M"}
	for range 4 {
		parts = append(parts, "\x1b[200~first line\r", "second line\r", "漢\r", "k", "last line\x1b[201~")
	}
	end, ended := make(chan struct{}), make(chan struct{})
	var typed []byte
	go func() {
		defer close(ended)
		for i := 0; ; i = (i + 1) % len(parts) {
			select {
			case <-end:
				if i == 0 {
					return
				}
			default:
			}
			c.ptmx.Write([]byte(parts[i]))
			typed = append(typed, parts[i]...)
			time.Sleep(time.Millisecond)
		}
	}()
	return func() string {
		close(end)
		<-ended
		return string(typed)
	}
}

// input returns what all apps have got together, and checks that none of them was
// replaced in the middle of something.
func (s *testSession) input() string {
	s.t.Helper()
	var got []byte
	var stream inputStream
	for _, match := range regexp.MustCompile(`(?m)^(?:key (.+)|(app .+))$`).FindAllStringSubmatch(notes(), -1) {
		if match[2] != "" && (stream.inPaste() || stream.torn()) {
			s.t.Errorf("%s has replaced the app after %q", match[2], got)
		}
		for _, key := range match[1] {
			got = append(got, byte(key))
			stream.track([]byte{byte(key)})
		}
	}
	return string(got)
}

// waitInput checks that the apps get want and nothing else.
func (s *testSession) waitInput(want string) {
	s.t.Helper()
	if !strings.HasPrefix(want, "\x1b[?2026;2$y") {
		want = "\x1b[?2026;2$y\x1b[?2027;2$y" + want // the first app always gets that
	}
	for end := time.Now().Add(10 * time.Second); strings.Count(notes(), "key ") < len(want) && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	if got := s.input(); got != want {
		n := 0
		for n < min(len(got), len(want)) && got[n] == want[n] {
			n++
		}
		s.t.Errorf("of %d bytes %d have arrived, and after %d they differ:\n got %.100q\nwant %.100q", len(want), len(got), n, got[n:], want[n:])
	}
}

func TestTypingGoesOnDuringRestart(t *testing.T) {
	for name, whenAsked := range map[string][]string{"knows mode 2026": {syncAnswer}, "does not answer": nil} {
		t.Run(name, func(t *testing.T) {
			s := startSession(t)
			c := startAttach(t, "work", whenAsked...)
			s.waitAttached(c, 1)
			stop := c.typeAlong()
			for i, build := range []string{"second", "third", "first", "second"} {
				s.restart(build)
				s.waitAttached(c, i+2)
			}
			time.Sleep(50 * time.Millisecond)
			s.waitInput(stop())
		})
	}
}

func TestRestartWaitsForEndOfPaste(t *testing.T) {
	s := startSession(t)
	conn, _ := s.connect()
	// The decoder takes the mark for the end of the title.
	WriteMsg(conn, MsgInput, []byte("\x1b]0;t\x1b[200~one\r"))
	s.waitNote("key \r")
	restarted := make(chan error)
	go func() { restarted <- Restart("work", s.build("second")) }()
	time.Sleep(300 * time.Millisecond)
	if strings.Contains(notes(), "second") {
		t.Error("the app is asked in the middle of a paste")
	}
	for _, part := range []string{"two", "\x1b[20", "1~", "k"} {
		WriteMsg(conn, MsgInput, []byte(part))
	}
	if err := <-restarted; err != nil {
		t.Error(err)
	}
	s.waitInput("\x1b]0;t\x1b[200~one\rtwo\x1b[201~k")
	s.quit()
}

// The rest of a paste may never come. Until its end the app takes everything for a
// part of it, also what another client sends.
func TestPasteEndsWithItsClient(t *testing.T) {
	t.Setenv(appTimeoutVar, "300ms")
	s := startSession(t)
	conn, _ := s.connect()
	WriteMsg(conn, MsgInput, []byte("\x1b[200~k"))
	s.waitNote("key k")
	if err := Restart("work", s.build("second")); err == nil || err.Error() != "something is being pasted" {
		t.Errorf("got %v", err)
	}
	WriteMsg(conn, MsgInput, []byte("l"))
	readUntil(t, conn, "[first got l]")
	conn.Close()
	s.restart("second")
	s.waitInput("\x1b[200~kl\x1b[201~")

	for _, leave := range []func(conn net.Conn){
		func(conn net.Conn) { WriteMsg(conn, MsgDetach, nil) },
		func(net.Conn) { s.connect() }, // takes its place
	} {
		os.Truncate(os.Getenv(logVar), 0)
		conn, _ := s.connect()
		WriteMsg(conn, MsgInput, []byte("\x1b[200~k"))
		s.waitNote("key k")
		leave(conn)
		s.waitNote("key ~\nkey k(?:\nkey .){5}\nkey ~")
	}
	s.quit()
}

// The app is replaced before the server, and gets the input that comes meanwhile.
func TestPasteGoesOnInNextServer(t *testing.T) {
	for name, tt := range map[string]struct {
		stuck      bool // the client does not leave in time
		first      byte // what the next one sends first
		rest, want string
	}{
		"client is gone":       {false, MsgPasting, "two", "two\x1b[201~"},
		"paste ends":           {false, MsgPasting, "two\x1b]0;x\x1b[201~k", "two\x1b]0;x\x1b[201~k"},
		"server does not wait": {true, MsgPasting, "two\r\x1b[201~k", "\x1b[201~\x1b[200~two\r\x1b[201~k"},
		"another client":       {false, MsgResize, "k", "\x1b[201~k"},
	} {
		t.Run(name, func(t *testing.T) { testPasteInNextServer(t, tt.stuck, tt.first, tt.rest, tt.want) })
	}
}

func testPasteInNextServer(t *testing.T, stuck bool, first byte, rest, want string) {
	s := startSession(t)
	conn, _ := s.connect()
	restarted := make(chan error, 1)
	go func() { restarted <- Restart("work", s.build("second")) }()
	for typ := byte(0); typ != MsgRestart; {
		var err error
		if typ, _, err = ReadMsg(conn); err != nil {
			t.Fatal(err)
		}
	}
	WriteMsg(conn, MsgInput, []byte("\x1b]0;t\x1b[200~one"))
	if !stuck {
		WriteMsg(conn, MsgRestart, nil)
	}
	if err := <-restarted; err != nil {
		t.Fatal(err)
	}
	conn, _ = s.connect()
	WriteMsg(conn, first, nil)
	WriteMsg(conn, MsgInput, []byte(rest))
	conn.Close()
	s.waitInput("\x1b]0;t\x1b[200~one" + want)
	s.quit()
	s.waitInput("\x1b]0;t\x1b[200~one" + want + "q") // nothing in between
}

// The next client gets the rest of a paste, which can begin within a character.
func TestPasteGoesOnInNextClient(t *testing.T) {
	ln := listenAs(t, "work")
	t.Setenv(logVar, filepath.Join(SocketDir(), "log"))
	c := startAttach(t, "work")
	conn := acceptTyping(t, ln, c)
	c.ptmx.WriteString("\x1b[200~one\r\xe6\xbc")
	readInput(t, conn, "\xbc")
	replace := func() (took time.Duration) {
		start := time.Now()
		WriteMsg(conn, MsgRestart, []byte(os.Args[0]))
		for typ := byte(0); typ != MsgRestart; {
			var err error
			if typ, _, err = ReadMsg(conn); err != nil {
				t.Fatal(err)
			}
		}
		took = time.Since(start)
		var err error
		if conn, err = ln.Accept(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		conn.SetDeadline(time.Now().Add(20 * time.Second))
		if typ, _, err := ReadMsg(conn); typ != MsgPasting {
			t.Errorf("the next client begins with %q, %v, and the server ends the paste", typ, err)
		}
		return took
	}
	replace()

	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
				c.ptmx.WriteString("\xa2\xe6\xbc")
			}
		}
	}()
	readInput(t, conn, "\xbc")
	if took := replace(); took > 900*time.Millisecond {
		t.Errorf("the client leaves after %v, because it takes the paste for keys", took)
	}
	close(stop)
	<-stopped

	sent := c.detach(t, conn)
	for range 50 {
		c.ptmx.WriteString("\xa2two\r\xe6\xbc")
		time.Sleep(time.Millisecond)
	}
	<-sent // the client has left the session
	c.ptmx.WriteString("\xa2\x1b[201~ls")
	if got := c.unread(t); got != "ls" {
		t.Errorf("the shell gets %q", got)
	}
}

// On a slow terminal the client comes to the message only after the last output. The server
// does not wait that long.
func TestClientGoesOnAfterConnectionIsClosed(t *testing.T) {
	ln := listenAs(t, "work")
	t.Setenv(logVar, filepath.Join(SocketDir(), "log"))
	c := startAttach(t, "work", syncAnswer)
	conn := acceptTyping(t, ln, c)
	c.ptmx.WriteString("\x1b[200~one\r")
	readInput(t, conn, "one\r")
	c.mu.Lock() // the terminal takes no more output
	WriteMsg(conn, MsgOutput, append(make([]byte, 1<<18), syncEnd...))
	WriteMsg(conn, MsgRestart, []byte(os.Args[0]))
	time.Sleep(50 * time.Millisecond)
	conn.Close()
	time.Sleep(50 * time.Millisecond)
	c.mu.Unlock()
	ln.SetDeadline(time.Now().Add(20 * time.Second))
	conn, err := ln.Accept()
	if err != nil {
		t.Fatalf("no other build goes on: %v, output %.200q", err, strings.ReplaceAll(c.output(), "\x00", ""))
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(20 * time.Second))
	if typ, _, err := ReadMsg(conn); typ != MsgPasting {
		t.Errorf("it begins with %q, %v", typ, err)
	}
	c.ptmx.WriteString("two\r\x1b[201~k")
	if got := readInput(t, conn, "k"); got != "two\r\x1b[201~k" {
		t.Errorf("it sends %q", got)
	}
}

// Otherwise the app would take what is typed next for the rest of the clipboard.
func TestClientThatGoesOnLeavesNoClipboardOpen(t *testing.T) {
	s := startSession(t)
	conn, _ := s.connect()
	const part = answerStart + "c;c2Vj"
	WriteMsg(conn, MsgInput, []byte(part))
	WriteMsg(conn, MsgRestart, nil)
	s.waitInput(part + answerCancel)
}

// The server cancels a clipboard that has come only in part when the client leaves, so the
// rest of it is no input any more.
func TestRestDoesNotFollowCancelledClipboard(t *testing.T) {
	for name, closed := range map[string]bool{"the server does not wait": true, "the client does not wait": false} {
		t.Run(name, func(t *testing.T) {
			ln := listenAs(t, "work")
			t.Setenv(logVar, filepath.Join(SocketDir(), "log"))
			c := startAttach(t, "work", syncAnswer)
			conn := acceptTyping(t, ln, c)
			c.ptmx.WriteString(answerStart + "c;c2Vj")
			readInput(t, conn, "c2Vj")
			WriteMsg(conn, MsgRestart, []byte(os.Args[0]))
			if !closed {
				for typ := byte(0); typ != MsgRestart; {
					var err error
					if typ, _, err = ReadMsg(conn); err != nil {
						t.Fatalf("the client does not go on: %v", err)
					}
				}
			}
			conn.Close()
			time.Sleep(50 * time.Millisecond)
			c.ptmx.WriteString("cmV0\ak")
			ln.SetDeadline(time.Now().Add(20 * time.Second))
			conn, err := ln.Accept()
			if err != nil {
				t.Fatalf("no other build goes on: %v, output %q", err, c.output())
			}
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(20 * time.Second))
			if got := readInput(t, conn, "k"); got != "k" {
				t.Errorf("the next client sends %q", got)
			}
		})
	}
}

// In the meantime the terminal must neither change what is typed nor act on it,
// and a paste needs the marks around it, or its lines are typed as commands.
func TestTerminalStaysReadyDuringRestart(t *testing.T) {
	s := startSession(t)
	c := s.attach()
	stop, cooked := make(chan struct{}), make(chan bool)
	go func() {
		seen := false
		for {
			select {
			case <-stop:
				cooked <- seen
				return
			default:
				state, err := term.GetState(c.tty.Fd())
				seen = seen || err != nil || state.Lflag&(unix.ICANON|unix.ECHO|unix.ISIG) != 0
			}
		}
	}()
	s.restart("second")
	s.waitAttached(c, 2)
	close(stop)
	if <-cooked {
		t.Error("the terminal was not in raw mode all the time")
	}
	off := func() []string {
		_, output, _ := strings.Cut(c.output(), attached)
		output = strings.ReplaceAll(output, attached, "") // the flags stay on
		return regexp.MustCompile(`\x1b\[\?(1049|2004|1003|1006|1004)l|\x1b\[>4m|\x1b\[<1u`).FindAllString(output, -1)
	}
	if got := off(); len(got) != 0 {
		t.Errorf("switched off are %q", got)
	}
	c.ptmx.Write([]byte("q"))
	c.waitExit(t, `[session "work" ended]`) // the terminal is as it was before the first client
	if got := off(); len(got) != 7 {
		t.Errorf("at the end switched off are %q", got)
	}
}

// The next client finds the terminal in the modes of the app.
func TestSessionEndsBeforeNextClientConnects(t *testing.T) {
	ln := listenAs(t, "work")
	t.Setenv(logVar, filepath.Join(SocketDir(), "log"))
	c := startAttach(t, "work")
	conn := acceptTyping(t, ln, c)
	ln.Close()
	WriteMsg(conn, MsgRestart, []byte(os.Args[0]))
	select {
	case <-c.exited:
	case <-time.After(20 * time.Second):
		t.Fatalf("client still running, output %q", c.output())
	}
	for _, want := range []string{"\x1b[?1049l", "cannot connect"} {
		for end := time.Now().Add(5 * time.Second); !strings.Contains(c.output(), want); time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("no %q in %q", want, c.output())
			}
		}
	}
	if after, err := term.GetState(c.tty.Fd()); err != nil || !reflect.DeepEqual(after, c.before) {
		t.Errorf("terminal settings not restored: %+v, %v, want %+v", after, err, c.before)
	}
	if left, err := filepath.Glob(filepath.Join(SocketDir(), "restart-*")); err != nil || len(left) != 0 {
		t.Errorf("left behind: %v, %v", left, err)
	}
}

// What a client has sent before it leaves must not get lost, and one that does
// not know the message must not hold up the restart.
func TestRestartWaitsForClient(t *testing.T) {
	s := startSession(t)
	leaving, _ := s.connect()
	go func() {
		for {
			if typ, _, err := ReadMsg(leaving); err != nil || typ == MsgRestart {
				break
			}
		}
		for range 300 {
			WriteMsg(leaving, MsgInput, []byte("k"))
		}
		leaving.Close()
	}()
	s.restart("second")
	for end := time.Now().Add(5 * time.Second); strings.Count(notes(), "key k") < 300; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("only %d of 300 keys have arrived", strings.Count(notes(), "key k"))
		}
	}

	staying, _ := s.connect()
	start := time.Now()
	s.restart("third")
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("took %v", took)
	}
	for {
		if _, _, err := ReadMsg(staying); errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatal("the connection is still open")
		} else if err != nil {
			break
		}
	}
	s.quit()
}

func TestModesSurviveServerRestart(t *testing.T) {
	s := startSession(t)
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(time.Millisecond) {
		_, modes := s.connect()
		if modes == focusTerminalModes {
			break
		}
		if time.Now().After(end) { // until then the app may not have drawn yet
			t.Fatalf("got %q\nwant %q", modes, focusTerminalModes)
		}
	}
	s.restart("second")
	if _, modes := s.connect(); modes != focusTerminalModes {
		t.Errorf("got %q\nwant %q", modes, focusTerminalModes)
	}
}

// The server may be replaced while the output stops in the middle of a sequence.
func TestCutOutputSurvivesRestart(t *testing.T) {
	image := "\x1bPq" + strings.Repeat("~", 1000) + "\x1b\\"
	for name, output := range map[string]string{
		"modes":  firstFrame + focusTerminal,
		"detach": "\x1b[?1002h" + string(detachOSC) + "\x1b[?1006h",
		"image":  image + "\x1b[?1002h",
	} {
		t.Run(name, func(t *testing.T) {
			var whole Server
			whole.receive([]byte(output))
			want := string(whole.modes.replay())
			for split := range len(output) + 1 {
				var before, after Server
				_, early := before.receive([]byte(output[:split]))
				received := before.received()
				if len(received) > 500 {
					t.Fatalf("split at %d: %d bytes are kept", split, len(received))
				}
				_, resumed := after.receive(received)
				_, late := after.receive([]byte(output[split:]))
				if got := string(after.modes.replay()); got != want {
					t.Fatalf("split at %d:\n got %q\nwant %q", split, got, want)
				}
				if resumed || name == "detach" && early == late {
					t.Fatalf("split at %d: detached before %v, while resuming %v, after %v", split, early, resumed, late)
				}
			}
		})
	}
}

// The programs go on even if the switch gets stuck halfway.
func TestServerThatCannotBeReplacedGoesOn(t *testing.T) {
	s := startSession(t)
	c := s.attach()
	binary := s.build("vanishing")
	err := Restart("work", binary)
	want := "the desktop was restarted, but not the server of the session: " + binary + ": no such file or directory"
	if err == nil || err.Error() != want {
		t.Errorf("got %v, want %s", err, want)
	}
	s.waitNote(fmt.Sprintf("app %d vanishing", s.app))
	select {
	case <-c.exited:
	case <-time.After(20 * time.Second):
		t.Fatal("the client is still there")
	}
	for _, want := range []string{`[detached from session "work", which is still running]`, binary + ": no such file or directory"} {
		for end := time.Now().Add(5 * time.Second); !strings.Contains(c.output(), want); time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("the client does not say %q: %q", want, c.output())
			}
		}
	}

	conn, modes := s.connect()
	if modes != focusTerminalModes {
		t.Errorf("got %q\nwant %q", modes, focusTerminalModes)
	}
	WriteMsg(conn, MsgInput, []byte("k"))
	readUntil(t, conn, "[vanishing got k]")
	s.restart("second")
	s.quit()
}

func TestSilentAppDoesNotBlockSession(t *testing.T) {
	t.Setenv(appTimeoutVar, "500ms")
	s := startSession(t)
	conn, _ := s.connect()
	binary := s.build("silent")
	if err := Restart("work", binary); err == nil || err.Error() != binary+" does not answer" {
		t.Errorf("got %v", err)
	}
	WriteMsg(conn, MsgInput, []byte("k"))
	readUntil(t, conn, "[silent got k]")
	if err := Restart("work", s.build("second")); err == nil || err.Error() != "the desktop does not answer" {
		t.Errorf("got %v", err)
	}
	s.quit()
}

// The app that connects again must not be taken for its successor.
func TestBrokenConnectionIsNoRestart(t *testing.T) {
	s := &Server{app: make(chan *net.UnixConn, 1)}
	broken, again := socketPair(t), socketPair(t)
	broken[1].Close()
	s.app <- broken[0]
	go func() {
		time.Sleep(50 * time.Millisecond)
		s.app <- again[0]
	}()
	if err := s.restartApp("/some/build"); err == nil || !strings.HasPrefix(err.Error(), "the desktop does not answer") {
		t.Errorf("got %v", err)
	}
}

// socketPair returns the two ends of a connection.
func socketPair(t *testing.T) (ends [2]*net.UnixConn) {
	t.Helper()
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(shortTempDir(t), "socket"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if ends[0], err = net.DialUnix("unix", nil, ln.Addr().(*net.UnixAddr)); err != nil {
		t.Fatal(err)
	}
	if ends[1], err = ln.AcceptUnix(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ends[0].Close()
		ends[1].Close()
	})
	return ends
}

func TestStaleControlSocketIsRemoved(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", shortTempDir(t))
	ended := exec.Command("true")
	if err := ended.Run(); err != nil {
		t.Fatal(err)
	}
	writeSessionFiles(t, "work", ended.Process.Pid)
	if err := os.WriteFile(ControlPath("work"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if SessionExists("work") {
		t.Error("the session exists")
	}
	if _, err := os.Stat(ControlPath("work")); !os.IsNotExist(err) {
		t.Errorf("the control socket is still there: %v", err)
	}
}
