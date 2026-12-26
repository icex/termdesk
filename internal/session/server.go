package session

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
	"github.com/creack/pty"
	"github.com/icex/termdesk/internal/clientenv"
	"github.com/icex/termdesk/internal/fileutil"
)

// detachOSC is the OSC sequence the app writes to trigger detach.
var detachOSC = []byte("\x1b]666;detach\x07")

// decrqmSyncReply tells BT that mode 2026 is supported (reset/known).
// This enables BT's synchronized output wrapping around frames.
var decrqmSyncReply = []byte("\x1b[?2026;2$y")

// decrqmGraphemeReply tells BT that mode 2027 (grapheme cluster width) is
// supported. Without this, BT's renderer uses codepoint-by-codepoint width
// (☀=1 + FE0F=0 = 1 cell) instead of grapheme width (☀️=2 cells), causing
// emoji to misalign all subsequent text on the same line.
var decrqmGraphemeReply = []byte("\x1b[?2027;2$y")

// Server manages a termdesk session: PTY, child app process, Unix socket, screen tracker.
type Server struct {
	name     string
	sockPath string
	pidPath  string

	ptmx  *os.File    // master side of the PTY
	ptyMu sync.Mutex  // protects ptmx.Write and pty.Setsize calls
	input inputStream // what the clients have sent; guarded by ptyMu
	proc  *os.Process // the child termdesk --app process

	listener *net.UnixListener

	clientMu      sync.Mutex
	writeMu       sync.Mutex
	client        net.Conn      // current connected client (nil if none)
	clientGone    chan struct{} // closed when all its input has been handled
	modes         termModes     // what the app's output has set so far; guarded by clientMu
	detachPending []byte        // held back, may become detachOSC; guarded by clientMu

	control    *net.UnixListener
	app        chan *net.UnixConn // the app waits there for MsgRestart
	restarting sync.Mutex

	reading, accepting sync.WaitGroup // the loops between app and client

	done     chan struct{}
	doneOnce sync.Once
}

// ServerOptions controls how the session server launches the child app.
type ServerOptions struct {
	AppCommand string
	AppArgs    []string
	AppEnv     []string
	AppDir     string
}

// NewServer creates and starts a new server for the named session.
func NewServer(name string, cols, rows int, opts ServerOptions) (*Server, error) {
	if err := EnsureSocketDir(); err != nil {
		return nil, fmt.Errorf("cannot create socket dir: %w", err)
	}
	var s *Server
	err := fileutil.WithLock(SocketPath(name), func() error {
		if serverPid(name) > 0 && socketPresent(SocketPath(name)) {
			return fmt.Errorf("session %q already exists", name)
		}
		var err error
		s, err = newServer(name, cols, rows, opts)
		return err
	})
	return s, err
}
func newServer(name string, cols, rows int, opts ServerOptions) (_ *Server, err error) {
	if err := EnsureSocketDir(); err != nil {
		return nil, fmt.Errorf("cannot create socket dir: %w", err)
	}

	if opts.AppCommand == "" {
		return nil, fmt.Errorf("missing app command")
	}

	sockPath := SocketPath(name)
	pidPath := PidPath(name)

	// Clean up stale files if present
	os.Remove(sockPath)
	os.Remove(ControlPath(name))
	os.Remove(ClientEnvPath(name))

	// The app connects to it when it starts.
	control, err := net.ListenUnix("unix", &net.UnixAddr{Name: ControlPath(name), Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("listen: %w", err)
	}
	defer func() {
		if err != nil {
			control.Close()
		}
	}()

	// Create PTY pair
	ptmx, tty, err := pty.Open()
	if err != nil {
		return nil, fmt.Errorf("pty.Open: %w", err)
	}

	// Set initial size
	if err := pty.Setsize(ptmx, &pty.Winsize{
		Rows: uint16(rows),
		Cols: uint16(cols),
	}); err != nil {
		ptmx.Close()
		tty.Close()
		return nil, fmt.Errorf("pty.Setsize: %w", err)
	}

	// What the user types is for the app from the start, before it has set the raw
	// mode itself: Ctrl+C must not end it. The mode of the output stays, for the
	// lines of a crash report.
	mode, err := term.GetState(tty.Fd())
	if err == nil {
		mode.Iflag, mode.Lflag = 0, 0
		err = term.SetState(tty.Fd(), mode)
	}
	if err != nil {
		ptmx.Close()
		tty.Close()
		return nil, fmt.Errorf("raw mode: %w", err)
	}

	// Launch child app process.
	cmd := exec.Command(opts.AppCommand, opts.AppArgs...)
	cmd.Stdin = tty
	cmd.Stdout = tty
	cmd.Stderr = tty
	appEnv := opts.AppEnv
	if appEnv == nil {
		appEnv = os.Environ() // what exec.Cmd does for a nil Env
	}
	cmd.Env = append(slices.Clone(appEnv), clientenv.PathVar+"="+ClientEnvPath(name))
	if opts.AppDir != "" {
		cmd.Dir = opts.AppDir
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid:  true,
		Setctty: true,
		Ctty:    0, // fd 0 in the child = tty (stdin was dup2'd to tty)
	}

	if err := cmd.Start(); err != nil {
		ptmx.Close()
		tty.Close()
		return nil, fmt.Errorf("start app: %w", err)
	}
	tty.Close() // server only needs the master side
	ptmx = fileutil.Pollable(ptmx)

	// Build the Server struct early so we can use ptyMu for the DECRQM write.
	s := &Server{
		name:     name,
		sockPath: sockPath,
		pidPath:  pidPath,
		ptmx:     ptmx,
		proc:     cmd.Process,
		control:  control,
		app:      make(chan *net.UnixConn, 1),
		done:     make(chan struct{}),
	}

	// Inject fake DECRQM response for mode 2026 (synchronized output)
	// into the PTY master. BT's input handler will see this on stdin and
	// enable sync output wrapping around frames. We do this BEFORE BT
	// starts its Run() loop so the response is queued in the PTY buffer.
	// SSH_TTY is set in BT's env to prevent Kitty keyboard and other
	// features that don't work through the PTY proxy, but SSH_TTY also
	// prevents BT from querying mode 2026 — so we inject the response
	// directly instead.
	s.ptyMu.Lock()
	ptmx.Write(decrqmSyncReply)
	ptmx.Write(decrqmGraphemeReply)
	s.ptyMu.Unlock()

	// Listen on Unix socket
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: sockPath, Net: "unix"})
	if err != nil {
		cmd.Process.Kill()
		ptmx.Close()
		return nil, fmt.Errorf("listen: %w", err)
	}

	// Write PID file
	if err := os.WriteFile(pidPath, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		// Log but don't fail — the session can still function without a PID file
		fmt.Fprintf(os.Stderr, "warning: could not write PID file: %v\n", err)
	}

	s.listener = listener
	return s, nil
}

// Run is the main server loop. Blocks until the child exits or SIGTERM.
func (s *Server) Run() error {
	defer s.cleanup()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigCh)

	s.start()
	go s.controlLoop()

	// Wait for child to exit
	childDone := make(chan struct{})
	go func() {
		s.proc.Wait()
		close(childDone)
	}()

	select {
	case <-sigCh:
		s.proc.Signal(syscall.SIGTERM)
	case <-childDone:
		// App exited normally (user quit)
	case <-s.done:
		// Server told to stop
	}

	return nil
}

// start runs the loops between app and client. A deadline ends them.
func (s *Server) start() {
	s.ptmx.SetReadDeadline(time.Time{})
	s.listener.SetDeadline(time.Time{})
	s.reading.Go(s.readPtyLoop)
	s.accepting.Go(s.acceptLoop)
}

// receive takes in output of the app. It returns what is meant for the client's
// terminal, and whether the app wants the client to be detached.
func (s *Server) receive(output []byte) (visible []byte, detach bool) {
	// PTY reads may split the detach OSC at any byte boundary.
	visible, detach = extractDetach(output, &s.detachPending)
	s.modes.track(visible)
	return visible, detach
}

// received returns a short output that has the same effect on a new server as
// all output so far.
func (s *Server) received() []byte {
	return slices.Concat(s.modes.replay(), s.modes.unfinished, s.detachPending)
}

// clientTimeout is how long a client may take nothing more before it is disconnected. So long
// the app cannot draw, but the programs in it go on. On a slow connection the terminal needs
// seconds for the output that the client has got already.
var clientTimeout = 10 * time.Second

// readPtyLoop reads from the master PTY and forwards to the client.
func (s *Server) readPtyLoop() {
	buf := make([]byte, 32768)

	for {
		n, err := s.ptmx.Read(buf)
		if n > 0 {
			s.clientMu.Lock()
			data, detach := s.receive(buf[:n])
			c := s.client
			s.clientMu.Unlock()
			if c != nil && len(data) > 0 {
				s.writeMu.Lock()
				c.SetWriteDeadline(time.Now().Add(clientTimeout))
				writeErr := WriteMsg(c, MsgOutput, data)
				c.SetWriteDeadline(time.Time{})
				s.writeMu.Unlock()
				if writeErr != nil && !isGone(writeErr) {
					s.disconnectIfCurrent(c)
				}
			}

			if detach {
				s.disconnectClient()
			}
		}
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return
		}
		if err != nil {
			s.stop()
			return
		}
	}
}

// isGone tells whether the client has closed the connection before it got a message.
// handleClient still reads what it has sent, and closes the connection then.
func isGone(err error) bool {
	return errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET)
}

// acceptLoop accepts incoming client connections. One client at a time.
func (s *Server) acceptLoop() {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return // listener closed, or a restart
		}

		// Disconnect existing client (new one replaces it)
		s.disconnectClient()

		// The client's terminal starts fresh: send it the modes the app has
		// set so far. Holding writeMu keeps the output after them behind them.
		gone := make(chan struct{})
		s.writeMu.Lock()
		s.clientMu.Lock()
		s.client, s.clientGone = conn, gone
		preamble := s.modes.replay()
		s.clientMu.Unlock()
		conn.SetWriteDeadline(time.Now().Add(clientTimeout))
		err = WriteMsg(conn, MsgRedraw, preamble)
		conn.SetWriteDeadline(time.Time{})
		s.writeMu.Unlock()
		if err != nil && !isGone(err) {
			s.disconnectClient()
			continue
		}

		// Force SIGWINCH to the child app so BT does a full redraw.
		// pty.Setsize to the same dimensions doesn't generate SIGWINCH,
		// so we send the signal explicitly.
		s.proc.Signal(syscall.SIGWINCH)

		go func() {
			defer close(gone)
			s.handleClient(conn)
		}()
	}
}

// handleClient reads messages from a connected client.
func (s *Server) handleClient(conn net.Conn) {
	for first := true; ; first = false {
		typ, payload, err := ReadMsg(conn)
		if first && typ != MsgPasting {
			s.endInput() // of a client that could not go on in a restart
		}
		if err != nil {
			s.disconnectIfCurrent(conn)
			s.endInput()
			return
		}

		switch typ {
		case MsgInput:
			s.ptyMu.Lock()
			s.write(payload)
			s.ptyMu.Unlock()

		case MsgPasting:
			s.goOnPasting()

		case MsgResize:
			if len(payload) == 4 {
				rows, cols := DecodeResize(payload)
				if rows < 1 || cols < 1 || rows > 4096 || cols > 4096 || int(rows)*int(cols) > 1<<20 {
					continue
				}
				s.ptyMu.Lock()
				pty.Setsize(s.ptmx, &pty.Winsize{
					Rows: rows,
					Cols: cols,
				})
				s.ptyMu.Unlock()
				// Explicitly signal the child — pty.Setsize doesn't always
				// generate SIGWINCH reliably through the PTY proxy.
				s.proc.Signal(syscall.SIGWINCH)
			}

		case MsgDetach:
			s.disconnectIfCurrent(conn)
			s.endInput()
			return

		case MsgRestart:
			// A paste goes on when it connects again. It drops the rest of a clipboard.
			s.disconnectIfCurrent(conn)
			s.cancelAnswer()
			return
		}
	}
}

// endInput ends a paste of a client that is gone, or the answer of its terminal. For the
// app everything else would be a part of it, whoever types it.
func (s *Server) endInput() {
	s.ptyMu.Lock()
	defer s.ptyMu.Unlock()
	if s.input.inPaste() {
		s.write([]byte(ansi.BracketedPasteEnd))
	}
	s.cancelAnswerLocked()
}

// cancelAnswer ends an answer of the terminal that has come only in part.
func (s *Server) cancelAnswer() {
	s.ptyMu.Lock()
	defer s.ptyMu.Unlock()
	s.cancelAnswerLocked()
}

func (s *Server) cancelAnswerLocked() {
	if s.input.pastes.answering() {
		s.write([]byte(answerCancel))
	}
}

// goOnPasting makes the next input a part of a paste. If the last one has been ended, because
// a restart did not wait for its client, that takes another one.
func (s *Server) goOnPasting() {
	s.ptyMu.Lock()
	defer s.ptyMu.Unlock()
	if !s.input.inPaste() {
		s.write([]byte(ansi.BracketedPasteStart))
	}
}

// write sends input to the app. The caller holds ptyMu.
func (s *Server) write(input []byte) {
	s.ptmx.Write(input)
	s.input.track(input)
}

// disconnectClient closes the currently-connected client and clears s.client.
// Callers that hold a reference to a specific conn (e.g. handleClient) should
// use disconnectIfCurrent to avoid closing a newer client that replaced theirs.
func (s *Server) disconnectClient() {
	s.clientMu.Lock()
	defer s.clientMu.Unlock()
	if s.client != nil {
		s.client.Close()
		s.client = nil
	}
}

// disconnectIfCurrent closes conn only if it is still the active client.
// This prevents an old handleClient goroutine (whose conn was replaced by
// acceptLoop) from closing the new client's connection when it finally
// notices its own conn was closed and tries to clean up.
func (s *Server) disconnectIfCurrent(conn net.Conn) {
	s.clientMu.Lock()
	defer s.clientMu.Unlock()
	if s.client == conn {
		s.client.Close()
		s.client = nil
		return
	}
	// Not the active client — ensure our own conn is closed without
	// touching s.client (which is someone else's newer conn).
	if conn != nil {
		conn.Close()
	}
}

// stop signals the server to shut down by closing the done channel.
// Safe to call multiple times from any goroutine.
func (s *Server) stop() {
	s.doneOnce.Do(func() { close(s.done) })
}

func (s *Server) cleanup() {
	s.listener.Close()
	s.control.Close()
	s.disconnectClient()
	s.ptmx.Close()
	os.Remove(s.sockPath)
	os.Remove(s.pidPath)
	os.Remove(ClientEnvPath(s.name))
}

// BuildAppEnv creates a sanitized environment for the child app process.
// Terminal-specific env vars (TERM_PROGRAM, KITTY_*, ITERM_*, etc.) are
// removed so that Bubble Tea v2 doesn't enable features like synchronized
// output or Kitty keyboard protocol that don't work through the PTY proxy.
// Graphics capability is detected from the host terminal's env BEFORE
// stripping and propagated via TERMDESK_GRAPHICS={kitty,sixel,iterm2}.
func BuildAppEnv() []string {
	// Detect Kitty graphics capability from the host terminal env BEFORE
	// stripping. The server process inherits the client's env vars.
	hasGraphics := false
	switch os.Getenv("TERM_PROGRAM") {
	case "WezTerm", "kitty", "ghostty":
		hasGraphics = true
	}
	if !hasGraphics && os.Getenv("KITTY_WINDOW_ID") != "" {
		hasGraphics = true
	}
	if !hasGraphics && os.Getenv("WEZTERM_PANE") != "" {
		hasGraphics = true
	}
	if !hasGraphics && (os.Getenv("KONSOLE_DBUS_SESSION") != "" || os.Getenv("KONSOLE_VERSION") != "") {
		hasGraphics = true
	}
	// Detect iTerm2 inline image support INDEPENDENTLY of Kitty.
	// Some terminals (WezTerm) support both Kitty and iTerm2 protocols.
	// Since they use different sequence types (APC vs OSC), both can be
	// active simultaneously without conflict.
	hasIterm2 := false
	tp := os.Getenv("TERM_PROGRAM")
	if tp == "iTerm.app" || tp == "WezTerm" {
		hasIterm2 = true
	}
	if !hasIterm2 && os.Getenv("LC_TERMINAL") == "iTerm2" {
		hasIterm2 = true
	}
	if !hasIterm2 && os.Getenv("ITERM_SESSION_ID") != "" {
		hasIterm2 = true
	}
	if !hasIterm2 && os.Getenv("WEZTERM_PANE") != "" {
		hasIterm2 = true
	}

	// Detect sixel support INDEPENDENTLY of Kitty/iTerm2.
	// Many terminals support multiple protocols (e.g. WezTerm supports all 3).
	// Sixel uses DCS sequences which don't conflict with Kitty (APC) or iTerm2 (OSC).
	hasSixel := false
	switch tp {
	case "WezTerm", "ghostty", "foot", "contour", "mlterm", "iTerm.app":
		hasSixel = true
	}
	if !hasSixel && os.Getenv("XTERM_VERSION") != "" {
		hasSixel = true
	}

	// Session re-propagation: pick up existing detection flags
	gfx := os.Getenv("TERMDESK_GRAPHICS")
	if !hasGraphics && gfx == "kitty" {
		hasGraphics = true
	}
	if !hasIterm2 && (gfx == "iterm2" || os.Getenv("TERMDESK_ITERM2") == "1") {
		hasIterm2 = true
	}
	if !hasSixel && (gfx == "sixel" || os.Getenv("TERMDESK_SIXEL") == "1") {
		hasSixel = true
	}

	skip := map[string]bool{
		"TERM": true, "COLORTERM": true,
		"TERM_PROGRAM": true, "TERM_PROGRAM_VERSION": true,
		"WT_SESSION": true, "VTE_VERSION": true,
		"LC_TERMINAL": true, "LC_TERMINAL_VERSION": true,
		// Preserve SSH_TTY for child apps' remote clipboard detection.
		// runApp supplies its own Bubble Tea environment for mode queries.
		// Managed by BuildAppEnv — strip to avoid duplicates.
		"TERMDESK": true, "TERMDESK_GRAPHICS": true,
		"TERMDESK_ITERM2": true, "TERMDESK_SIXEL": true,
		"TERMDESK_HOST_TERM_PROGRAM": true,
		clientenv.PathVar:            true, // set per session by newServer
	}
	var env []string
	for _, e := range os.Environ() {
		k, _, _ := strings.Cut(e, "=")
		if skip[k] || strings.HasPrefix(k, "KITTY_") || strings.HasPrefix(k, "ITERM_") {
			continue
		}
		env = append(env, e)
	}
	// Preserve the client terminal's COLORTERM for proper color profile
	// detection. Defaults to truecolor for modern terminals.
	colorterm := os.Getenv("COLORTERM")
	if colorterm == "" {
		colorterm = "truecolor"
	}
	env = append(env,
		"TERM=xterm-256color",
		"COLORTERM="+colorterm,
		"TERMDESK=1",
	)
	// Preserve the real host TERM_PROGRAM so the --app child (and grandchild
	// terminals it spawns) can propagate the actual terminal identity to image
	// tools (kitten, chafa) instead of spoofing a generic "WezTerm" fallback
	// that some tools special-case in unhelpful ways (e.g. chafa shrinking
	// images to 1 cell). We strip TERM_PROGRAM itself above to avoid BT v2
	// feature conflicts, and read back this shadow var in HostTermProgram.
	if hp := os.Getenv("TERM_PROGRAM"); hp != "" {
		env = append(env, "TERMDESK_HOST_TERM_PROGRAM="+hp)
	}
	if hasGraphics {
		env = append(env, "TERMDESK_GRAPHICS=kitty")
	} else if hasIterm2 {
		env = append(env, "TERMDESK_GRAPHICS=iterm2")
	} else if hasSixel {
		env = append(env, "TERMDESK_GRAPHICS=sixel")
	}
	// iTerm2 support flag — can be alongside Kitty since they use different
	// sequence types (APC vs OSC). Enables imgcat etc. in WezTerm/iTerm2.
	if hasIterm2 {
		env = append(env, "TERMDESK_ITERM2=1")
		// Propagate iTerm2 detection env vars so that child tools (imgcat,
		// etc.) detect inline image protocol support. TERM_PROGRAM is
		// stripped to prevent BT v2 feature conflicts, but LC_TERMINAL
		// and ITERM_SESSION_ID are safe and widely checked.
		env = append(env, "LC_TERMINAL=iTerm2")
		env = append(env, "ITERM_SESSION_ID=termdesk")
	}
	// Sixel support flag — can be alongside Kitty since they use different
	// sequence types (DCS vs APC). Enables img2sixel etc. in WezTerm/foot.
	if hasSixel {
		env = append(env, "TERMDESK_SIXEL=1")
	}
	return env
}

// extractDetach removes complete control markers and retains only a possible
// marker prefix at the end of a read. Ordinary frame bytes flow immediately.
func extractDetach(data []byte, pending *[]byte) ([]byte, bool) {
	if len(*pending) > 0 {
		data = append(*pending, data...)
		*pending = nil
	}
	found := bytes.Contains(data, detachOSC)
	if found {
		data = bytes.ReplaceAll(data, detachOSC, nil)
	}
	for n := min(len(data), len(detachOSC)-1); n > 0; n-- {
		if bytes.Equal(data[len(data)-n:], detachOSC[:n]) {
			*pending = append([]byte(nil), data[len(data)-n:]...)
			data = data[:len(data)-n]
			break
		}
	}
	return data, found
}
