package terminal

import (
	"errors"
	"fmt"
	"slices"

	"charm.land/cvt"
	"github.com/icex/termdesk/internal/handover"
	"github.com/icex/termdesk/internal/vtstate"
)

// CaptureState returns what another build needs to go on with this terminal.
// That changes nothing here. The terminal must be paused.
func (t *Terminal) CaptureState() (handover.Terminal, error) {
	e, ok := t.emu.(*scrollEmulator)
	if !ok {
		return handover.Terminal{}, errors.New("unknown terminal emulator")
	}
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	emu, err := vtstate.Capture(e.SafeEmulator.Emulator)
	if err != nil {
		return handover.Terminal{}, err
	}
	s := handover.Terminal{
		Fd: int(t.pty.Fd()), Pid: t.pty.Pid(),
		Cols: e.Width(), Rows: e.Height(), Emulator: emu,
		SkipImage: t.skipString,
	}
	// Each step of the processing holds back what it cannot judge yet, so the last
	// one has the oldest output.
	s.Unfinished = slices.Concat(t.unfinishedIterm2File(), t.iterm2OSCBuf, t.sixelDCSBuf, t.kittyAPCBuf, t.osc52Buf, t.osc667Buf, t.heldTail)
	s.KittyOwners, s.OtherKeysOwner = t.keys.Owners()

	t.mu.Lock()
	defer t.mu.Unlock()
	s.MouseMode, s.MouseOwner = t.mouseMode, t.mouseOwner
	s.AppState = t.appState
	s.Scrolled = t.scrolled
	s.Input = slices.Clone(t.unsent)
	s.PromptUntil = t.promptUntil
	s.History = make([]handover.Line, t.scrollLen)
	for i := range s.History {
		s.History[i] = t.scrollRing[(t.scrollHead-t.scrollLen+i+t.scrollCap)%t.scrollCap].export()
	}
	return s, nil
}

// newFromState creates a terminal that goes on where another one was. If it
// fails, it leaves p alone.
func newFromState(p Pty, s handover.Terminal) (t *Terminal, err error) {
	if err := checkSize(s.Cols, s.Rows); err != nil {
		return nil, err
	}
	defer func() {
		if r := recover(); r != nil {
			t, err = nil, fmt.Errorf("invalid state: %v", r)
		}
	}()
	native := cvt.NewSafeEmulator(s.Cols, s.Rows)
	t = prepareTerminal(p, native, s.Cols, s.Rows)
	if err := vtstate.Restore(native.Emulator, s.Emulator); err != nil {
		return nil, err
	}
	t.mouseMode, t.mouseOwner = s.MouseMode, s.MouseOwner
	t.keys.SetOwners(s.KittyOwners, s.OtherKeysOwner)
	t.appState = s.AppState
	t.heldTail = s.Unfinished
	t.skipString = s.SkipImage
	for _, l := range s.History {
		line, err := importLine(l)
		if err != nil {
			return nil, err
		}
		t.addHistory(line)
	}
	t.scrolled = s.Scrolled
	t.unsent = s.Input
	t.promptUntil = s.PromptUntil
	t.start()
	t.WriteInput(nil) // writes what is unsent
	return t, nil
}

func (l historyLine) export() handover.Line {
	runs := make([]handover.Run, len(l.runs))
	for i, r := range l.runs {
		runs[i] = handover.Run{
			Fg: handover.NewColor(r.fg), Bg: handover.NewColor(r.bg), Attrs: r.attrs,
			Count: r.count, Bytes: r.bytes, Width: r.width, Cols: r.cols,
		}
	}
	return handover.Line{Text: l.text, Runs: runs, Cols: l.cols}
}

func importLine(l handover.Line) (historyLine, error) {
	runs := make([]cellRun, len(l.Runs))
	var text, cols int64
	for i, r := range l.Runs {
		runs[i] = cellRun{
			fg: r.Fg.Color(), bg: r.Bg.Color(), attrs: r.Attrs,
			count: r.Count, bytes: r.Bytes, width: r.Width, cols: r.Cols,
		}
		if r.Count < 0 || r.Bytes < 0 || r.Cols < 1 {
			return historyLine{}, errors.New("invalid line in the scrollback")
		}
		text += int64(r.Count) * int64(r.Bytes)
		cols += int64(r.Count) * int64(r.Cols)
		if text > int64(len(l.Text)) || cols > int64(l.Cols) {
			return historyLine{}, errors.New("invalid line in the scrollback")
		}
	}
	return historyLine{text: l.Text, runs: runs, cols: l.Cols}, nil
}
