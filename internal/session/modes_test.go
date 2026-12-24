package session

import (
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
)

// What the app writes with its first frame, and once a terminal has the focus.
const (
	firstFrame = "\x1b[>4m\x1b[?1049h\x1b[?2026h\x1b[?25l\x1b[?2027h\x1b[?5W\x1b[?2004h\x1b[?1004h" +
		"\x1b[?1003h\x1b[?1006h\x1b[>4;2m\x1b[>1u\x1b[?u\x1b[4;2mMenü\x1b[m\x1b[?2026l"
	firstFrameModes = "\x1b[?1049h\x1b[?25l\x1b[?2027h\x1b[?2004h\x1b[?1004h\x1b[?1003h\x1b[?1006h\x1b[>4;2m\x1b[<1u\x1b[>1u" +
		"\x1b[?2026l"

	focusTerminal      = "\x1b[?2026h\x1b]12;#61afef\x07\x1b[1 q\x1b[5;7H\x1b[?25h\x1b[?2026l"
	focusTerminalModes = "\x1b[?1049h\x1b[?25l\x1b[?2027h\x1b[?2004h\x1b[?1004h\x1b[?1003h\x1b[?1006h\x1b[>4;2m\x1b[<1u\x1b[>1u" +
		"\x1b]12;#61afef\x07\x1b[1 q\x1b[?25h\x1b[?2026l"
)

func TestTermModesReplay(t *testing.T) {
	tests := []struct{ name, output, want string }{
		{"before the first frame", "", "\x1b[?1049h\x1b[?25l"},
		{"first frame", firstFrame, firstFrameModes},
		{"terminal focused", firstFrame + focusTerminal, focusTerminalModes},
		{"cursor hidden again", "\x1b]12;#61afef\x07\x1b[1 q\x1b[?25h\x1b]112\x07\x1b[?25l", "\x1b[?1049h\x1b[?25l\x1b[1 q\x1b]112\x07"},
		{"cursor color replaced", "\x1b]12;#111111\x07\x1b]12;#222222\x1b\\", "\x1b[?1049h\x1b[?25l\x1b]12;#222222\x07"},
		{"several modes in one sequence", "\x1b[?1002;1006h\x1b[?1002l", "\x1b[?1049h\x1b[?25l\x1b[?1006h\x1b[?1002l"},
		{"keyboard flags changed in place", "\x1b[>1u\x1b[=3;1u", "\x1b[?1049h\x1b[?25l\x1b[<1u\x1b[>3u"},
		{"keyboard flags popped", "\x1b[>4;2m\x1b[>1u\x1b[>4m\x1b[<1u", "\x1b[?1049h\x1b[?25l\x1b[>4m\x1b[<1u"},
		{"alt screen left", "\x1b[?1049h\x1b[?1049l", "\x1b[?1049h\x1b[?25l"},
		{"attached inside a frame", "\x1b[?2026hhalf", "\x1b[?1049h\x1b[?25l\x1b[?2026h"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// PTY reads may end anywhere.
			for split := range len(tt.output) + 1 {
				var m termModes
				m.track([]byte(tt.output[:split]))
				m.track([]byte(tt.output[split:]))
				if got := string(m.replay()); got != tt.want {
					t.Fatalf("split at %d:\n got %q\nwant %q", split, got, tt.want)
				}
			}
		})
	}
}

// attachTestServer runs the PTY and accept loops of a server. The returned
// functions write app output and attach a client, which returns the preamble.
func attachTestServer(t *testing.T) (write func(string), attach func() (net.Conn, string)) {
	t.Helper()
	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	sockPath := filepath.Join(shortTempDir(t), "test.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sockPath, Net: "unix"})
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	cmd := newTestCmd(tty)
	if err := cmd.Start(); err != nil {
		t.Fatalf("cmd.Start: %v", err)
	}
	s := &Server{ptmx: ptmx, listener: ln, proc: cmd.Process, done: make(chan struct{})}
	go s.readPtyLoop()
	go s.acceptLoop()
	t.Cleanup(func() {
		ln.Close()
		s.disconnectClient()
		cmd.Process.Kill()
		cmd.Wait()
		tty.Close()
		ptmx.Close()
	})
	write = func(out string) { tty.Write([]byte(out)) }
	attach = func() (net.Conn, string) {
		conn, err := net.Dial("unix", sockPath)
		if err != nil {
			t.Fatalf("Dial: %v", err)
		}
		t.Cleanup(func() { conn.Close() })
		conn.SetDeadline(time.Now().Add(20 * time.Second))
		typ, preamble, err := ReadMsg(conn)
		if err != nil || typ != MsgRedraw {
			t.Fatalf("no preamble: got %c %q, %v", typ, preamble, err)
		}
		return conn, string(preamble)
	}
	return write, attach
}

// readUntil returns what a client has received once end has arrived.
func readUntil(t *testing.T, conn net.Conn, end string) string {
	t.Helper()
	var got string
	for !strings.Contains(got, end) {
		_, payload, err := ReadMsg(conn)
		if err != nil {
			t.Fatalf("ReadMsg: %v after %q", err, got)
		}
		got += string(payload)
	}
	return got
}

func TestReattachedClientGetsModesSetBefore(t *testing.T) {
	write, attach := attachTestServer(t)
	first, _ := attach()
	write(firstFrame + focusTerminal + "drawn")
	readUntil(t, first, "drawn")

	if _, preamble := attach(); preamble != focusTerminalModes {
		t.Errorf("reattached client got %q\nwant %q", preamble, focusTerminalModes)
	}
}

// A client often connects while the app draws its first frame. Missing a mode
// loses keys or mouse reports; pushing the keyboard flags twice leaves them
// on after the app has popped them once.
func TestClientAttachedDuringFirstFrameGetsEachModeOnce(t *testing.T) {
	frame := strings.SplitAfter(strings.ReplaceAll(firstFrame, "\x1b", "|\x1b"), "|")
	for n := range 3 * len(frame) {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			write, attach := attachTestServer(t)
			started, drawn := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(drawn)
				for i, seq := range frame {
					if i == n%len(frame) {
						close(started)
					}
					write(strings.TrimSuffix(seq, "|"))
				}
			}()
			<-started
			conn, preamble := attach()
			<-drawn
			write("end")
			got := preamble + readUntil(t, conn, "end")
			for _, seq := range []string{"\x1b[?2027h", "\x1b[?2004h", "\x1b[?1004h", "\x1b[?1003h", "\x1b[?1006h", "\x1b[>4;2m", "\x1b[>1u"} {
				if count := strings.Count(got, seq); count != 1 {
					t.Errorf("client got %q %d times in %q", seq, count, got)
				}
			}
		})
	}
}
