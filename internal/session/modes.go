package session

import (
	"fmt"
	"slices"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/ansi/parser"
)

// termModes follows the terminal modes in the app's output. The app sets most
// of them once, with its first frame, so a client that attaches later only
// gets them if they are replayed. The zero value is ready to use.
type termModes struct {
	parser     *ansi.Parser
	changed    []termMode // in the order the app has set or reset them
	unfinished []byte     // the sequence that the output has stopped in, or its start
}

// maxUnfinished is longer than any sequence that sets a mode. Images are longer.
const maxUnfinished = 256

type termMode struct {
	name string
	seq  string // gives a terminal the same state
}

// track updates the modes from the next piece of output.
func (m *termModes) track(output []byte) {
	if m.parser == nil {
		m.parser = ansi.NewParser()
		m.parser.SetHandler(ansi.Handler{HandleCsi: m.handleCsi, HandleOsc: m.handleOsc})
	}
	for _, b := range output {
		m.parser.Advance(b)
		if m.parser.State() == parser.GroundState {
			m.unfinished = m.unfinished[:0]
		} else if len(m.unfinished) < maxUnfinished {
			m.unfinished = append(m.unfinished, b)
		}
	}
}

// replay returns the sequences that bring a terminal into the modes of the app. It
// may be a fresh one, or still have the modes from before a restart. The app always
// starts on the alt screen with a hidden cursor.
func (m *termModes) replay() []byte {
	seq := []byte("\x1b[?1049h\x1b[?25l")
	for _, mode := range m.changed {
		seq = append(seq, mode.seq...)
	}
	return seq
}

// change records the sequence for the state of a mode. Without one, the state is what
// replay starts with.
func (m *termModes) change(name, seq string) {
	m.changed = slices.DeleteFunc(m.changed, func(mode termMode) bool { return mode.name == name })
	if seq != "" {
		m.changed = append(m.changed, termMode{name, seq})
	}
}

func (m *termModes) handleCsi(cmd ansi.Cmd, params ansi.Params) {
	first, _, _ := params.Param(0, 0)
	prefix, final := cmd.Prefix(), cmd.Final()
	switch {
	case prefix == '?' && (final == 'h' || final == 'l'):
		params.ForEach(0, func(_, mode int, _ bool) {
			name := fmt.Sprintf("?%d", mode)
			seq := "\x1b[" + name + string(final)
			if mode == 1049 || mode == 25 && final == 'l' {
				seq = ""
			}
			m.change(name, seq)
		})
	case prefix == '>' && final == 'm' && first == 4:
		seq := ansi.ResetModifyOtherKeys
		if level, _, _ := params.Param(1, 0); level > 0 {
			seq = ansi.ModifyOtherKeys(level)
		}
		m.change("modifyOtherKeys", seq)
	case (prefix == '>' || prefix == '=') && final == 'u':
		// In place of those from before a restart, if there are any.
		m.change("kitty keyboard", ansi.PopKittyKeyboard(1)+ansi.PushKittyKeyboard(first))
	case prefix == '<' && final == 'u':
		m.change("kitty keyboard", ansi.PopKittyKeyboard(1))
	case cmd.Intermediate() == ' ' && final == 'q':
		m.change("cursor style", ansi.SetCursorStyle(first))
	}
}

func (m *termModes) handleOsc(cmd int, data []byte) {
	switch cmd {
	case 12:
		m.change("cursor color", "\x1b]"+string(data)+"\x07")
	case 112:
		m.change("cursor color", ansi.ResetCursorColor)
	}
}
