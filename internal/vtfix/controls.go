package vtfix

import (
	"bytes"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/ansi/parser"
)

// ControlsFirst puts control characters that come in the middle of an escape
// sequence in front of it. Terminals execute them at once and then go on with the
// sequence, but the parser of the emulator overwrites its command with them:
// CSI 2 BS D becomes CSI L. A sequence does nothing before its last character, so
// the order makes no difference otherwise.
//
// The last bytes of the result, as many as unfinished says, are a sequence that is
// not complete. They must wait for the next output, because it may begin with
// control characters.
func ControlsFirst(output []byte) (ordered []byte, unfinished int) {
	if bytes.IndexByte(output, ansi.ESC) < 0 {
		return output, 0
	}
	done := 0   // that much of output is in ordered
	begin := -1 // of the last sequence, as long as it may go on
	for i := 0; ; i++ {
		// Output full of colors has thousands of sequences, but few control
		// characters. Only a sequence with one of them behind its ESC is of interest.
		for i < len(output) && output[i] >= 0x20 {
			i++
		}
		if i < len(output) && output[i] == ansi.ESC {
			begin = i
			continue
		}
		if begin >= 0 {
			length, controls, complete := sequence(output[begin:])
			if !complete {
				unfinished = length - controls
			}
			if controls > 0 {
				// The ESC in front ends a string, which would swallow the control
				// characters.
				ordered = append(append(ordered, output[done:begin]...), ansi.ESC)
				done = begin + length
				for _, first := range []bool{true, false} {
					for _, b := range output[begin:done] {
						if isControl(b) == first {
							ordered = append(ordered, b)
						}
					}
				}
				i = done - 1
			}
			begin = -1
		}
		if i == len(output) {
			break
		}
	}
	if done > 0 {
		output = append(ordered, output[done:]...)
	}
	return output, unfinished
}

// isControl reports whether b is executed in the middle of a sequence. CAN and SUB
// cancel it, and ESC begins another one.
func isControl(b byte) bool {
	return b < 0x20 && b != ansi.CAN && b != ansi.SUB && b != ansi.ESC
}

// sequence returns the length of the escape sequence that data begins with, the
// number of control characters in it, and whether it is complete. It ends where it
// ends for the parser of the emulator. Strings such as OSC have rules of their own,
// so that only their first two characters count.
func sequence(data []byte) (length, controls int, complete bool) {
	state := byte(parser.EscapeState)
	for length = 1; length < len(data); length++ {
		b := data[length]
		if isControl(b) {
			controls++
			continue
		}
		if b < 0x20 || b >= 0x80 {
			return length, controls, true
		}
		state, _ = parser.Table.Transition(state, b)
		switch state {
		case parser.EscapeState, parser.EscapeIntermediateState,
			parser.CsiEntryState, parser.CsiParamState, parser.CsiIntermediateState:
		default:
			return length + 1, controls, true
		}
	}
	return length, controls, false
}
