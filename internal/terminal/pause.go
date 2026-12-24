package terminal

import (
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"charm.land/cvt"
	"github.com/icex/termdesk/internal/handover"
	"github.com/icex/termdesk/internal/logging"
)

// Pause stops reading what the program prints, until Resume or Close. The program
// itself goes on, until the kernel has no room left for its output. All that has
// been read is on the screen when Pause returns, and all input is written or part
// of the state. Nothing may be sent to the terminal while it is paused.
func (t *Terminal) Pause(timeout time.Duration) error {
	if err := t.pty.SetDeadline(time.Unix(1, 0)); err != nil {
		return fmt.Errorf("the terminal cannot be paused: %w", err)
	}
	expired := time.NewTimer(timeout)
	defer expired.Stop()
	select {
	case <-t.readTurn:
	case <-expired.C:
		_ = t.pty.SetDeadline(time.Time{})
		return errPauseTimeout
	}

	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	replied := false
	for {
		if t.unprocessed.Load() == 0 {
			if !replied {
				// The replies to that are on their way through inputForwardLoop. It
				// has passed them on when it reads again.
				_, _ = t.emu.InputPipe().Write(nil)
				replied = true
			}
			if t.unwritten.Load() == 0 {
				return nil
			}
		}
		select {
		case <-tick.C:
		case <-expired.C:
			t.Resume()
			return errPauseTimeout
		}
	}
}

var errPauseTimeout = errors.New("the terminal is busy")

// Resume continues after Pause.
func (t *Terminal) Resume() {
	_ = t.pty.SetDeadline(time.Time{})
	t.readTurn <- struct{}{}
	t.WriteInput(nil) // writes what is unsent
}

// Adopt goes on with a terminal of the build that this one replaced. The program
// stays, whatever happens: if its state is of no use, it gets an empty screen and
// has to draw again. If there is no terminal, the descriptor is left alone.
func Adopt(s handover.Terminal, cellPixelW, cellPixelH int) (*Terminal, error) {
	p, err := adoptPty(s.Fd, s.Pid, uint16(cellPixelW), uint16(cellPixelH))
	if err != nil {
		return nil, err
	}
	t, err := newFromState(p, s)
	if err != nil {
		logging.Error("cannot restore the terminal of process %d: %v", s.Pid, err)
		cols, rows := s.Cols, s.Rows
		if checkSize(cols, rows) != nil {
			cols, rows = 80, 24
		}
		t = newTerminal(p, cvt.NewSafeEmulator(cols, rows), cols, rows)
		// The program only hears of a size that is not the last one.
		_ = p.Resize(uint16(rows+1), uint16(cols))
		_ = p.Resize(uint16(rows), uint16(cols))
	}
	t.SetCellPixelSize(cellPixelW, cellPixelH)
	return t, nil
}

// Preview rebuilds a terminal without the program, to find out whether the state
// is of use.
func Preview(s handover.Terminal, cellPixelW, cellPixelH int) (*Terminal, error) {
	t, err := newFromState(noPty{}, s)
	if err != nil {
		return nil, err
	}
	t.SetCellPixelSize(cellPixelW, cellPixelH)
	return t, nil
}

// noPty is a PTY without a program.
type noPty struct{}

func (noPty) Read([]byte) (int, error)       { return 0, io.EOF }
func (noPty) Write(data []byte) (int, error) { return len(data), nil }
func (noPty) SetDeadline(time.Time) error    { return nil }
func (noPty) Resize(rows, cols uint16) error { return nil }
func (noPty) Close() error                   { return nil }
func (noPty) Signal(os.Signal) error         { return nil }
func (noPty) Pid() int                       { return 0 }
func (noPty) Fd() uintptr                    { return ^uintptr(0) }
