package session

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"syscall"
	"time"

	"github.com/icex/termdesk/internal/fileutil"
	"github.com/icex/termdesk/internal/handover"
)

// appTimeout is how long the app may take to connect, and half of the time that
// it may take to refuse a restart. The user may take as long to paste something.
var appTimeout = 10 * time.Second

// controlLoop accepts requests to the session.
func (s *Server) controlLoop() {
	for {
		conn, err := s.control.AcceptUnix()
		if err != nil {
			return // listener closed
		}
		go s.handleRequest(conn)
	}
}

func (s *Server) handleRequest(conn *net.UnixConn) {
	typ, payload, _ := ReadMsg(conn)
	switch typ {
	case MsgHello:
		if string(payload) == strconv.Itoa(s.proc.Pid) {
			s.keepApp(conn)
			return
		}
		WriteMsg(conn, MsgResult, []byte("this is not the app of the session"))
	case MsgRestart:
		err := s.restart(string(payload), conn)
		WriteMsg(conn, MsgResult, []byte(err.Error()))
	}
	conn.Close()
}

// restart makes another build go on in place of the app, the attached client and
// this server. It returns only if that fails.
func (s *Server) restart(binary string, requester *net.UnixConn) error {
	if !s.restarting.TryLock() {
		return errors.New("restart already in progress")
	}
	defer s.restarting.Unlock()

	// Nothing may change if the build cannot take over from the server.
	if err := s.ptmx.SetReadDeadline(time.Time{}); err != nil {
		return fmt.Errorf("the session cannot be paused: %w", err)
	}
	path, _, err := s.save(requester)
	if err != nil {
		return err
	}
	err = handover.Check(binary, path)
	os.Remove(path)
	if err != nil {
		return err
	}
	if err := s.restartApp(binary); err != nil {
		return err
	}

	s.listener.SetDeadline(time.Unix(1, 0))
	s.accepting.Wait()
	s.moveClient(binary)
	s.ptmx.SetReadDeadline(time.Unix(1, 0))
	s.reading.Wait()
	path, fds, err := s.save(requester)
	if err == nil {
		err = handover.Exec(binary, []string{"--server", s.name, "--resume", path}, fds)
		os.Remove(path)
	}
	s.start()
	return fmt.Errorf("the desktop was restarted, but not the server of the session: %w", err)
}

// restartApp asks the app to replace itself, and waits for its successor. The app
// reads ahead, so what the user types from now on waits for the successor.
func (s *Server) restartApp(binary string) error {
	app, err := s.connectedApp()
	if err != nil {
		return fmt.Errorf("the desktop %w", err)
	}
	release, err := s.holdInput()
	if err != nil {
		s.keepApp(app)
		return err
	}
	defer release()
	if err := WriteMsg(app, MsgRestart, []byte(binary)); err != nil {
		app.Close()
		return fmt.Errorf("the desktop %w: %w", errNoAnswer, err)
	}
	app.SetReadDeadline(time.Now().Add(2 * appTimeout))
	typ, reason, err := ReadMsg(app)
	if err == nil && typ == MsgReady {
		s.ptmx.SetWriteDeadline(time.Now().Add(appTimeout))
		_, err = s.ptmx.WriteString(inputEnd)
		s.ptmx.SetWriteDeadline(time.Time{})
		if err == nil {
			_, reason, err = ReadMsg(app)
		}
	}
	app.SetReadDeadline(time.Time{})
	if err == nil {
		s.keepApp(app)
		return errors.New(string(reason))
	}
	app.Close()
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return fmt.Errorf("the desktop %w", errNoAnswer)
	}

	// Its end of the connection was closed when the other build took its place.
	if app, err = s.connectedApp(); err != nil {
		return fmt.Errorf("%s %w", binary, err)
	}
	s.keepApp(app)
	return nil
}

// holdInput stops the input of the app where another one can go on with it. The
// rest waits until release is called.
func (s *Server) holdInput() (release func(), err error) {
	err = fmt.Errorf("the desktop %w", errNoAnswer) // it takes no input
	for end := time.Now().Add(appTimeout); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if !s.ptyMu.TryLock() {
			continue
		}
		if !s.input.torn() && !s.input.inPaste() {
			return s.ptyMu.Unlock, nil
		}
		s.ptyMu.Unlock()
		err = errors.New("something is being pasted")
	}
	return nil, err
}

var errNoAnswer = errors.New("does not answer")

// connectedApp takes the connection of the app, and waits for it if necessary.
func (s *Server) connectedApp() (*net.UnixConn, error) {
	select {
	case app := <-s.app:
		return app, nil
	case <-time.After(appTimeout):
		return nil, errNoAnswer
	}
}

// keepApp keeps the connection of the app until the next restart.
func (s *Server) keepApp(app *net.UnixConn) {
	select {
	case old := <-s.app:
		old.Close()
	default:
	}
	s.app <- app
}

// moveClient makes the attached client go on as another build, which connects
// anew. What it has sent before that is still passed on.
func (s *Server) moveClient(binary string) {
	s.writeMu.Lock()
	s.clientMu.Lock()
	client, gone := s.client, s.clientGone
	s.client = nil
	s.clientMu.Unlock()
	if client != nil {
		client.SetWriteDeadline(time.Now().Add(2 * time.Second))
		WriteMsg(client, MsgRestart, []byte(binary))
	}
	s.writeMu.Unlock()
	if client == nil {
		return
	}
	for range 2 {
		select {
		case <-gone:
			return
		case <-time.After(time.Second): // it does not know the message, or is stuck
			client.Close()
		}
	}
}

// save writes the state of the server to a file and returns the descriptors in it.
func (s *Server) save(requester *net.UnixConn) (path string, fds []int, err error) {
	for _, file := range []syscall.Conn{s.listener, s.control, s.ptmx, requester} {
		conn, err := file.SyscallConn()
		if err == nil {
			err = conn.Control(func(fd uintptr) { fds = append(fds, int(fd)) })
		}
		if err != nil {
			return "", nil, err
		}
	}
	state := handover.Server{Listener: fds[0], Control: fds[1], Pty: fds[2], Requester: fds[3], App: s.proc.Pid}
	s.clientMu.Lock()
	state.Output = s.received()
	s.clientMu.Unlock()
	if s.ptyMu.TryLock() { // otherwise the app takes no input
		state.Pasting = s.input.inPaste()
		s.ptyMu.Unlock()
	}
	path, err = handover.Save(SocketDir(), handover.State{Server: &state})
	return path, fds, err
}

// ResumeServer returns a server that goes on in the process of one that has saved
// its state in a file.
func ResumeServer(name, stateFile string) (*Server, error) {
	state, err := handover.Load(stateFile)
	if err != nil {
		return nil, err
	}
	old := state.Server
	if old == nil {
		return nil, errors.New("the state is not that of a server")
	}
	s := &Server{
		name:     name,
		sockPath: SocketPath(name),
		pidPath:  PidPath(name),
		ptmx:     fileutil.Inherited(old.Pty, "/dev/ptmx"),
		app:      make(chan *net.UnixConn, 1),
		done:     make(chan struct{}),
	}
	s.receive(old.Output)
	s.input.pastes.pasting = old.Pasting
	if s.listener, err = inheritedListener(old.Listener); err != nil {
		return nil, err
	}
	if s.control, err = inheritedListener(old.Control); err != nil {
		return nil, err
	}
	if s.proc, err = os.FindProcess(old.App); err != nil {
		return nil, err
	}
	requester := fileutil.Inherited(old.Requester, "requester")
	defer requester.Close()
	WriteMsg(requester, MsgResult, nil)
	return s, nil
}

func inheritedListener(fd int) (*net.UnixListener, error) {
	f := fileutil.Inherited(fd, "listener")
	defer f.Close()
	ln, err := net.FileListener(f)
	if err != nil {
		return nil, err
	}
	listener, ok := ln.(*net.UnixListener)
	if !ok {
		ln.Close()
		return nil, fmt.Errorf("descriptor %d is no Unix socket", fd)
	}
	listener.SetUnlinkOnClose(true) // clients take a socket that is left for a running session
	return listener, nil
}
