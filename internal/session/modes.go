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
	set        []termMode // in the order the app set them
	unfinished []byte     // the sequence that the output has stopped in, or its start
}

// maxUnfinished is longer than any sequence that sets a mode. Images are longer.
const maxUnfinished = 256

type termMode struct {
	name string
	seq  string // puts a terminal into this mode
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

// replay returns the sequences that bring a fresh terminal into the modes the
// app has set. The app always starts on the alt screen with a hidden cursor.
func (m *termModes) replay() []byte {
	seq := []byte("\x1b[?1049h\x1b[?25l")
	for _, mode := range m.set {
		seq = append(seq, mode.seq...)
	}
	return seq
}

// change records the sequence for a mode, or forgets the mode if seq is empty.
func (m *termModes) change(name, seq string) {
	m.set = slices.DeleteFunc(m.set, func(mode termMode) bool { return mode.name == name })
	if seq != "" {
		m.set = append(m.set, termMode{name, seq})
	}
}

func (m *termModes) handleCsi(cmd ansi.Cmd, params ansi.Params) {
	first, _, _ := params.Param(0, 0)
	prefix, final := cmd.Prefix(), cmd.Final()
	switch {
	case prefix == '?' && (final == 'h' || final == 'l'):
		params.ForEach(0, func(_, mode int, _ bool) {
			name, seq := fmt.Sprintf("?%d", mode), ""
			if final == 'h' && mode != 1049 { // replay starts with the alt screen
				seq = "\x1b[" + name + "h"
			}
			m.change(name, seq)
		})
	case prefix == '>' && final == 'm' && first == 4:
		seq := ""
		if level, _, _ := params.Param(1, 0); level > 0 {
			seq = ansi.ModifyOtherKeys(level)
		}
		m.change("modifyOtherKeys", seq)
	case (prefix == '>' || prefix == '=') && final == 'u':
		m.change("kitty keyboard", ansi.PushKittyKeyboard(first))
	case prefix == '<' && final == 'u':
		m.change("kitty keyboard", "")
	case cmd.Intermediate() == ' ' && final == 'q':
		m.change("cursor style", ansi.SetCursorStyle(first))
	}
}

func (m *termModes) handleOsc(cmd int, data []byte) {
	switch cmd {
	case 12:
		m.change("cursor color", "\x1b]"+string(data)+"\x07")
	case 112:
		m.change("cursor color", "")
	}
}
