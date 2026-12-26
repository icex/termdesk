package session

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
	"golang.org/x/sys/unix"

	"github.com/icex/termdesk/internal/clientenv"
	"github.com/icex/termdesk/internal/handover"
	"github.com/icex/termdesk/internal/logging"
	"github.com/icex/termdesk/internal/ttyprobe"
)

// Attach connects to the named session and proxies I/O until detach or disconnect.
// If start is not nil, it creates the session. The terminal is raw and marks pastes by
// then: what the user types meanwhile is for the session and must arrive unchanged.
func Attach(name string, start func() error) error {
	if err := CheckName(name); err != nil {
		return err
	}
	return attach(name, nil, start)
}

// ResumeClient goes on in the process of a client that has saved its state in a
// file. The terminal is as that has left it, in the modes of the app.
func ResumeClient(name, stateFile string) error {
	state, err := handover.Load(stateFile)
	if err != nil {
		return err
	}
	if state.Client == nil {
		return errors.New("the state is not that of a client")
	}
	return attach(name, state.Client, nil)
}

// attach does the work of Attach, or goes on with that of an old client.
func attach(name string, old *handover.Client, start func() error) error {
	// At a logout, or when the terminal is closed, detach as usual instead of
	// leaving the terminal in the modes of the app.
	sigStop := make(chan os.Signal, 1)
	signal.Notify(sigStop, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigStop)

	// Put terminal in raw mode. Do this first: connecting replaces the attached
	// client, and without a terminal this one could not take its place.
	fd := os.Stdin.Fd()
	oldState, err := term.MakeRaw(fd)
	if err != nil {
		return fmt.Errorf("raw mode: %w", err)
	}
	var sent inputStream // what the user types for the session
	if old != nil {
		oldState.Termios = old.Terminal
		sent.pastes.pasting = old.Pasting
	} else {
		os.Stdout.WriteString("\x1b[?2004h")
	}

	if start != nil {
		err = start()
	}
	if err == nil {
		err = validateSocketDir()
	}
	var conn net.Conn
	var stopped, stop *os.File
	if err == nil {
		if stopped, stop, err = os.Pipe(); err == nil {
			conn, err = net.Dial("unix", SocketPath(name))
		}
		if err != nil {
			err = fmt.Errorf("cannot connect to session %q: %w", name, err)
		}
	}
	if start == nil && old == nil && errors.Is(err, os.ErrNotExist) {
		err = fmt.Errorf("session %q not found", name)
	}
	if err != nil {
		sent.track(ttyprobe.Typed(nil))
		dropRest(os.Stdin, os.Stdout, &sent)
		if old != nil {
			resetTerminal(os.Stdout)
		} else {
			os.Stdout.WriteString("\x1b[?2004l")
		}
		term.Restore(fd, oldState)
		return err
	}

	// New panes should use this client's display, not the one (if any) the
	// session was created with. Attaching still works without it.
	if err := clientenv.Save(ClientEnvPath(name), os.Environ()); err != nil {
		logging.Error("record client display for session %q: %v", name, err)
	}

	// Handle SIGWINCH for resize forwarding. The size can also change while the terminal
	// is asked below.
	sigWinch := make(chan os.Signal, 1)
	signal.Notify(sigWinch, syscall.SIGWINCH)

	if sent.inPaste() {
		WriteMsg(conn, MsgPasting, nil) // before anything else, or the paste is ended
	}

	// Send initial terminal size
	sendCurrentSize(conn)

	// Probe the terminal for mode 2026 (synchronized output) support.
	// Must be done AFTER raw mode (so we can read the response) and
	// BEFORE starting the I/O goroutines (so the response isn't consumed
	// by clientWriteLoop, which sends what the user has typed meanwhile).
	// After a restart the answer is known.
	state := handover.Client{Terminal: oldState.Termios}
	if old != nil {
		state.Sync = old.Sync
	} else {
		state.Sync = probeSync2026(os.Stdin, os.Stdout)
	}

	// Read from server, write to stdout
	out := &sessionOutput{terminal: os.Stdout}
	shown := make(chan error, 1)
	go func() {
		defer close(shown)
		shown <- clientReadLoop(conn, out, state.Sync)
	}()

	// Handle SIGWINCH in its own goroutine so resize is forwarded
	// immediately, even while the user isn't typing. Without this, resize
	// only takes effect after the next keystroke/click.
	go func() {
		for range sigWinch {
			sendCurrentSize(conn)
		}
	}()

	// Read from stdin, write to server
	typed := make(chan error, 1)
	go func() {
		defer close(typed)
		typed <- clientWriteLoop(os.Stdin, conn, stopped, &sent)
	}()

	select {
	case err = <-shown:
	case err = <-typed:
	case <-sigStop:
		signal.Stop(sigStop) // a second signal ends a client that is stuck
	}
	if err == errClosed {
		// The read loop comes to its end now. The server may have told it before that another
		// build shall go on.
		out.over.Store(true)
		select {
		case err = <-shown:
		case <-sigStop:
			signal.Stop(sigStop)
		}
	}

	// What has been read here must arrive. The next client reads the rest, or the shell.
	stop.Close()
	select {
	case <-typed:
	case <-time.After(time.Second): // the server does not wait longer
	}
	var next goOnAs
	if errors.As(err, &next) {
		WriteMsg(conn, MsgRestart, nil)
	}
	signal.Stop(sigWinch)
	close(sigWinch) // unblocks the for-range goroutine
	conn.Close()
	<-typed // if it was stuck, it cannot send any more

	if next != "" {
		if state.Pasting = sent.inPaste(); !state.Pasting {
			dropRest(os.Stdin, os.Stdout, &sent) // the server cancels a clipboard that has come in part
		}
		err = goOn(name, string(next), state)
	} else if err != nil {
		logging.Info("connection to session %q: %v", name, err)
		err = nil
	}
	<-shown // nothing of the session may come after the reset
	dropRest(os.Stdin, os.Stdout, &sent)

	// Reset terminal state: undo everything the BT app has enabled.
	resetTerminal(os.Stdout)

	// Restore terminal (raw → cooked mode)
	term.Restore(fd, oldState)

	// A server that ends removes its socket before it disconnects the client.
	// If the session is still there, the user has detached, another client has
	// taken over, or the connection has stalled.
	if stillRuns(name) {
		fmt.Fprintf(os.Stderr, "\r\n[detached from session %q, which is still running]\r\n", name)
	} else {
		fmt.Fprintf(os.Stderr, "\r\n[session %q ended]\r\n", name)
	}
	return err
}

// dropRest reads the rest of a paste whose beginning the session has got. The shell
// would take its lines for commands. The same goes for the clipboard.
func dropRest(in, out *os.File, sent *inputStream) {
	if sent.pastes.pasting {
		out.WriteString("\x1b[?1002l\x1b[?1003l") // or it goes on as long as the mouse moves
	}
	for sent.pastes.pasting || sent.pastes.answering() {
		n, err := unix.Poll([]unix.PollFd{{Fd: int32(in.Fd()), Events: unix.POLLIN}}, 2000)
		if err == unix.EINTR {
			continue
		}
		rest := make([]byte, 1) // what follows is for the shell
		if sent.pastes.pasting {
			rest = make([]byte, len(ansi.BracketedPasteEnd)-sent.pastes.matched)
		}
		if n > 0 {
			n, _ = in.Read(rest)
		}
		if n <= 0 {
			return // it does not end
		}
		sent.track(rest[:n])
	}
}

// goOn makes another build go on as the client, in this process. It returns only if
// that fails. The terminal stays in the modes of the app: what the user types now
// must mean the same as before, and a paste needs its marks.
func goOn(name, binary string, state handover.Client) error {
	os.Stdout.WriteString(endOutput)
	path, err := handover.Save(SocketDir(), handover.State{Client: &state})
	if err != nil {
		return err
	}
	defer os.Remove(path)
	if err := handover.Check(binary, path); err != nil {
		return err
	}
	return handover.Exec(binary, []string{"attach", name, "--resume", path}, nil)
}

// goOnAs is how the read loop ends when the server wants another build to go on
// as the client: the path of the build.
type goOnAs string

func (binary goOnAs) Error() string { return "go on as " + string(binary) }

// endOutput ends what a replaced client may have been cut off in: an image, a frame,
// a link, colored text, or a scroll region.
const endOutput = "\x1b\\\x1b[?2026l\x1b]8;;\x1b\\\x1b[m\x1b[r"

// resetTerminal writes ANSI escape sequences to undo the modes enabled by
// the Bubble Tea app: alt screen, keyboard protocols, mouse tracking, focus
// reports, bracketed paste, custom colors, and the cursor.
func resetTerminal(f *os.File) {
	seq := []byte(endOutput)
	seq = append(seq, "\x1b[>4m"...) // reset modifyOtherKeys
	// The alt screen has its own stack of Kitty keyboard flags, so clear them
	// before leaving it. Sessions older than Bubble Tea 2.0.9 set the flags
	// in place instead of pushing them.
	seq = append(seq, "\x1b[<1u\x1b[=0;1u"...)
	seq = append(seq, "\x1b[?1049l"...)  // exit alt screen
	seq = append(seq, "\x1b[?1002l"...)  // disable mouse cell motion
	seq = append(seq, "\x1b[?1003l"...)  // disable mouse all motion
	seq = append(seq, "\x1b[?1006l"...)  // disable SGR mouse encoding
	seq = append(seq, "\x1b[?1004l"...)  // disable focus reports
	seq = append(seq, "\x1b[?2004l"...)  // disable bracketed paste
	seq = append(seq, "\x1b[?2027l"...)  // disable grapheme cluster widths
	seq = append(seq, "\x1b[?7h"...)     // enable auto-wrap, off while a corner is drawn
	seq = append(seq, "\x1b[?25h"...)    // show cursor
	seq = append(seq, "\x1b[0 q"...)     // reset cursor style
	seq = append(seq, "\x1b[0m"...)      // reset all SGR attributes
	seq = append(seq, "\x1b]110\x07"...) // reset default foreground (OSC 110)
	seq = append(seq, "\x1b]111\x07"...) // reset default background (OSC 111)
	seq = append(seq, "\x1b]112\x07"...) // reset cursor color (OSC 112)
	seq = append(seq, "\x1b[2J"...)      // clear screen
	seq = append(seq, "\x1b[H"...)       // move cursor to home
	f.Write(seq)
}

// Synchronized output mode 2026 markers.
var (
	syncStart = []byte("\x1b[?2026h")
	syncEnd   = []byte("\x1b[?2026l")
)

// probeSync2026 queries the terminal for mode 2026 support via DECRQM.
// Returns true if the terminal responds positively within 100ms.
// Must be called in raw mode before I/O goroutines start.
func probeSync2026(in *os.File, out *os.File) bool {
	resp := ttyprobe.Ask(in, out, "\x1b[?2026$p", `\x1b\[\?2026[;\d]*\$y`, 100*time.Millisecond)
	// Any valid DECRQM response means the terminal knows mode 2026.
	// Value 0 = not recognized, anything else = supported.
	return resp != nil && !bytes.Contains(resp, []byte(";0$y"))
}

// sessionOutput takes the output of the session for the terminal until that is over. The rest
// is of no use, because the screen is cleared then. A slow terminal would need seconds for it,
// and send the shell a report whenever the mouse moves meanwhile.
type sessionOutput struct {
	terminal *os.File
	over     atomic.Bool
}

func (o *sessionOutput) Write(output []byte) (written int, err error) {
	for part := range slices.Chunk(output, 4096) {
		if o.over.Load() {
			return len(output), nil
		}
		n, err := o.terminal.Write(part)
		written += n
		if err != nil {
			return written, err
		}
	}
	return written, nil
}

// clientReadLoop dispatches to sync or basic read loop based on terminal capability.
func clientReadLoop(conn net.Conn, out io.Writer, termHasSync bool) error {
	if termHasSync {
		return clientReadLoopSync(conn, out)
	}
	return clientReadLoopBasic(conn, out)
}

// clientReadLoopSync is the fast path for terminals that support mode 2026.
// Passes BT's output through as-is (including native sync markers) with
// frame-aligned flushing. The terminal handles sync markers natively.
// An 8ms ticker acts as safety valve for non-frame data.
func clientReadLoopSync(conn net.Conn, out io.Writer) error {
	var buf bytes.Buffer
	var mu sync.Mutex

	ticker := time.NewTicker(8 * time.Millisecond)
	defer ticker.Stop()
	tickerDone := make(chan struct{})
	defer close(tickerDone)
	go func() {
		for {
			select {
			case <-ticker.C:
				mu.Lock()
				if buf.Len() > 0 {
					buf.WriteTo(out)
				}
				mu.Unlock()
			case <-tickerDone:
				return
			}
		}
	}()

	for {
		typ, payload, err := ReadMsg(conn)
		if err != nil {
			mu.Lock()
			buf.WriteTo(out)
			mu.Unlock()
			if err == io.EOF {
				return nil
			}
			return err
		}
		switch typ {
		case MsgOutput, MsgRedraw:
			mu.Lock()
			buf.Write(payload)
			// Flush on frame boundary — sync end marker means BT
			// completed a frame. Pass through as-is; the terminal
			// handles mode 2026 markers natively.
			if bytes.Contains(payload, syncEnd) {
				buf.WriteTo(out)
			}
			mu.Unlock()
		case MsgRestart:
			mu.Lock()
			buf.WriteTo(out)
			mu.Unlock()
			return goOnAs(payload)
		}
	}
}

// clientReadLoopBasic is the path for terminals without mode 2026 (e.g. Termux).
// Rate-limited vsync: uses BT's sync markers as frame boundary hints and
// enforces a minimum interval between flushes. Rapid frames get coalesced
// into one write, reducing flicker over slow transports like SSH.
func clientReadLoopBasic(conn net.Conn, out io.Writer) error {
	var buf bytes.Buffer
	var mu sync.Mutex
	var lastFlush time.Time

	const minInterval = 30 * time.Millisecond // ~33fps cap

	// Safety-valve ticker: flush held data that wasn't flushed by frame
	// boundaries (startup sequences, query responses, rate-limited frames).
	ticker := time.NewTicker(minInterval)
	defer ticker.Stop()
	tickerDone := make(chan struct{})
	defer close(tickerDone)
	go func() {
		for {
			select {
			case <-ticker.C:
				mu.Lock()
				basicFlush(&buf, out, &lastFlush)
				mu.Unlock()
			case <-tickerDone:
				return
			}
		}
	}()

	for {
		typ, payload, err := ReadMsg(conn)
		if err != nil {
			mu.Lock()
			basicFlush(&buf, out, &lastFlush)
			mu.Unlock()
			if err == io.EOF {
				return nil
			}
			return err
		}
		switch typ {
		case MsgOutput, MsgRedraw:
			mu.Lock()
			buf.Write(payload)
			// Frame-aligned + rate-limited flush: only flush when we have
			// a complete frame AND enough time has passed since last flush.
			// This coalesces rapid frame bursts into single writes.
			if bytes.Contains(buf.Bytes(), syncEnd) {
				if time.Since(lastFlush) >= minInterval {
					basicFlush(&buf, out, &lastFlush)
				}
				// else: hold it — ticker will pick it up
			}
			mu.Unlock()
		case MsgRestart:
			mu.Lock()
			basicFlush(&buf, out, &lastFlush)
			mu.Unlock()
			return goOnAs(payload)
		}
	}
}

// basicFlush strips sync markers and writes accumulated data in one call.
func basicFlush(buf *bytes.Buffer, out io.Writer, lastFlush *time.Time) {
	if buf.Len() == 0 {
		return
	}
	data := buf.Bytes()
	clean := bytes.ReplaceAll(data, syncStart, nil)
	clean = bytes.ReplaceAll(clean, syncEnd, nil)
	if len(clean) > 0 {
		out.Write(clean)
	}
	buf.Reset()
	*lastFlush = time.Now()
}

// errClosed is how the write loop ends when the server has closed the connection.
var errClosed = errors.New("connection closed")

// clientWriteLoop reads from stdin and sends to the server. Once the other end of
// stop is closed, it returns where another client can go on: the app does not wait
// for the rest of a key until that is there. When the connection is closed, it returns
// at once, because the input is for the shell then.
func clientWriteLoop(in *os.File, conn net.Conn, stop *os.File, sent *inputStream) error {
	defer stop.Close() // not earlier, by the garbage collector
	buf := make([]byte, 4096)
	send := func(input []byte) error {
		for part := range slices.Chunk(ttyprobe.Typed(input), len(buf)) {
			sent.track(part) // even if it gets lost, the shell must not get the rest of a paste
			if WriteMsg(conn, MsgInput, part) != nil {
				return errClosed
			}
		}
		return nil
	}
	forward := func() error {
		n, err := in.Read(buf)
		return cmp.Or(send(buf[:n]), err)
	}
	if err := send(nil); err != nil { // typed while the terminal was asked
		return err
	}
	fds := []unix.PollFd{{Fd: int32(in.Fd()), Events: unix.POLLIN}, {Fd: int32(stop.Fd()), Events: unix.POLLIN}, {Fd: -1}}
	if socket, ok := conn.(syscall.Conn); ok {
		if raw, err := socket.SyscallConn(); err == nil {
			raw.Control(func(fd uintptr) { fds[2].Fd = int32(fd) })
		}
	}
	stopping := false
	for !stopping || sent.torn() {
		wait := -1
		if stopping {
			wait = 10
		}
		if _, err := unix.Poll(fds, wait); err == unix.EINTR {
			continue
		}
		switch {
		case fds[2].Revents != 0:
			return errClosed
		case fds[1].Revents != 0:
			stopping, fds[1].Fd = true, -1
		case fds[0].Revents != 0:
			if err := forward(); err != nil {
				return err
			}
		}
	}
	return nil
}

func sendCurrentSize(conn net.Conn) {
	w, h, err := term.GetSize(os.Stdout.Fd())
	if err != nil {
		return
	}
	WriteMsg(conn, MsgResize, EncodeResize(uint16(h), uint16(w)))
}
