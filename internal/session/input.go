package session

import (
	"bytes"
	"time"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

// InputEnd is the mode whose report marks the end of the input for the app that is
// there. The mode does not exist, so no terminal sends such a report.
const InputEnd = ansi.DECMode(9026)

var inputEnd = ansi.ReportMode(InputEnd, ansi.ModeNotRecognized)

// keyTimeout is longer than the app waits for the rest of a key.
const keyTimeout = 2 * uv.DefaultEscTimeout

// inputStream follows the input of the app, to tell where another app can go on with
// it: not within a paste, which is taken as a whole, and not within a key or a
// character. The zero value is ready to use.
type inputStream struct {
	decoder uv.EventDecoder // the app reads its input with the same one
	rest    []byte          // the start of a key, a character or a report
	last    time.Time       // when it came
	pasting bool
}

// track updates the state from the next piece of input.
func (in *inputStream) track(input []byte) {
	in.torn() // if so, the app still waits for the rest
	in.rest = append(in.rest, input...)
	in.last = time.Now()
	in.scan(false)
}

// torn tells whether the input has just stopped within a key or a character.
func (in *inputStream) torn() bool {
	if time.Since(in.last) > keyTimeout {
		in.scan(true)
	}
	return len(in.rest) > 0
}

// scan takes in what is complete, or everything if the rest of it has not come in
// time.
func (in *inputStream) scan(late bool) {
	for len(in.rest) > 0 {
		n, event := in.decode()
		_, unfinished := event.(uv.UnknownEvent)
		if n == len(in.rest) && (in.rest[n-1] == ansi.ESC || n > 1 && len(bytes.TrimLeft(in.rest, "\x1b")) == 1) {
			unfinished = true // Escape or Alt+[, or something longer
		}
		if unfinished && !late {
			return
		}
		switch event.(type) {
		case uv.PasteStartEvent:
			in.pasting = true
		case uv.PasteEndEvent:
			in.pasting = false
		}
		in.rest = in.rest[n:]
	}
	in.rest = nil
}

// decode returns the first event of the rest, and its length.
func (in *inputStream) decode() (n int, event uv.Event) {
	defer func() {
		if recover() != nil { // it is garbage, for which the decoder is not prepared
			n, event = len(in.rest), nil
		}
	}()
	return in.decoder.Decode(in.rest)
}
