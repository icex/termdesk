package session

import (
	"bytes"
	"encoding/base64"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

// InputEnd is the mode whose report marks the end of the input for the app that is
// there. The mode does not exist, so no terminal sends such a report.
const InputEnd = ansi.DECMode(9026)

var inputEnd = ansi.ReportMode(InputEnd, ansi.ModeNotRecognized)

// keyTimeout is longer than the app waits for the rest of a key.
const keyTimeout = 2 * uv.DefaultEscTimeout

// Input is the input of the app. The decoder of Bubble Tea gets a single character in
// place of the text of a paste, or of the clipboard. It is a file, because Bubble Tea
// sets the mode of the terminal, and waits for it before each read.
type Input struct {
	*os.File
	mu     sync.Mutex // guards pastes
	pastes pasteFilter
	texts  sync.Map
}

// NewInput returns the input of an app that reads from this terminal.
func NewInput(tty *os.File) *Input {
	in := &Input{File: tty}
	in.pastes.texts = &in.texts
	return in
}

// Read reads from the terminal once, because more may not be there.
func (in *Input) Read(p []byte) (int, error) {
	input := make([]byte, len(p)/2-8) // an empty paste gets nearly twice as long
	n, err := in.File.Read(input)
	in.mu.Lock()
	defer in.mu.Unlock()
	return copy(p, in.pastes.filter(input[:n])), err
}

// ClipboardArrives tells whether something of the clipboard has come that the app has not
// got yet: a part, or all of it a moment ago.
func (in *Input) ClipboardArrives() bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	_, kept := in.texts.Load(in.pastes.char())
	return in.pastes.answering() || kept && time.Since(in.pastes.last) < answerTimeout
}

// Text returns a text from what the decoder has made of it. That is more than a
// character if a paste has begun with a mark that only the decoder knows.
func (in *Input) Text(content string) string {
	for i, char := range content {
		if text, ok := in.texts.LoadAndDelete(char); ok {
			return content[:i] + text.(string) + content[i+utf8.RuneLen(char):]
		}
	}
	return content
}

// pasteFilter takes the text of pastes out of the input. The decoder would take it for
// typed input: it drops escape sequences, and one that does not end takes the end mark
// along, so that everything typed later belongs to the paste.
//
// The same goes for the clipboard, if the terminal answers with it. The decoder begins
// anew with each piece of such an answer, and takes the rest of it for keys when nothing
// comes for 50 ms.
type pasteFilter struct {
	pasting bool
	answer  bool      // the clipboard is on its way
	matched int       // how much of the next mark has come
	last    time.Time // when the last input came
	text    []byte    // of the paste that has begun, with the end mark, or the answer
	texts   *sync.Map // of the others by their character; nil if nobody needs them
	count   rune
	before  byte // the last one of the typed input
}

const (
	answerStart  = "\x1b]52;"
	answerCancel = "\x18"
)

// answerTimeout is how long an answer can pause without being given up.
var answerTimeout = 5 * time.Second

// answering tells whether the rest of an answer is expected.
func (f *pasteFilter) answering() bool {
	return f.answer && time.Since(f.last) < answerTimeout
}

// filter returns the next piece of input as the decoder gets it.
func (f *pasteFilter) filter(input []byte) []byte {
	// The decoder has taken the start of a mark for keys if the rest comes late. The user
	// can type a mark, but not the whole rest at once: that is a paste. It is late if the
	// app was busy, or if the connection is slow.
	if pause := time.Since(f.last); !f.pasting && pause > uv.DefaultEscTimeout {
		text, complete := bytes.CutPrefix(input, []byte(ansi.BracketedPasteStart[f.matched:]))
		if complete && f.matched > len("\x1b[") {
			// The decoder drops a start like this one, and replaced() sends a whole mark. So
			// the rest would only be typed. But the program has got a shorter start as Escape
			// or Alt+[, and the typed rest completes the mark there. A shell would run the
			// lines of the paste without it.
			input, f.matched, f.pasting = text, 0, true
		} else if !complete && pause > keyTimeout {
			f.matched = 0
		}
	}
	if f.answer && !f.answering() && !bytes.HasPrefix(input, []byte(answerCancel)) {
		f.answer, f.text = false, nil
	}
	f.last = time.Now()
	if f.texts == nil { // only what may be a report or the end of the text matters
		f.text = f.text[max(0, len(f.text)-longestReport):]
	}
	out := make([]byte, 0, len(input)+16)
	report := 0 // where the position in an old mouse report begins
	for i := 0; i < len(input); i++ {
		b := input[i]
		if b == ansi.ESC && !f.pasting && bytes.HasPrefix(input[i:], []byte(answerStart)) {
			f.answer, f.matched, f.text, f.before = true, 0, nil, 0
			i += len(answerStart) - 1
			continue
		}
		if f.answer {
			if f.before != ansi.ESC && (b == ansi.ESC || inAnswer(b)) {
				f.text = append(f.text, b)
				f.before = b
				continue
			}
			f.answer = false
			if b == ansi.BEL || b == ansi.ST || b == '\\' && f.before == ansi.ESC {
				out = append(out, f.answered()...)
				continue
			}
			// It has been broken off, and this is something else.
			f.text = nil
			if f.before == ansi.ESC {
				out = append(out, ansi.ESC)
				f.matched = 1
			}
			if b == ansi.CAN || b == ansi.SUB {
				continue
			}
		}
		mark := ansi.BracketedPasteStart
		if !f.pasting {
			// The decoder holds back an Alt key as long as there is more input, so one that
			// is held down has no effect. With a second ESC it is the same key, but longer
			// than what the decoder waits for. These characters begin or end something else.
			if i > 0 && f.before == ansi.ESC && b < 0x80 && strings.IndexByte("\x1b[]OPX^_\\", b) < 0 {
				out = append(out, ansi.ESC)
			}
			out = append(out, b)
			if f.before == 0x9b && b == 'M' {
				report = len(out)
			}
			f.before = b
		} else {
			mark = ansi.BracketedPasteEnd
			f.text = append(f.text, b)
			if strings.IndexByte("MmIO", b) >= 0 && f.dropReport() {
				continue
			}
		}
		if b != mark[f.matched] {
			f.matched = 0 // only its first byte is ESC
		}
		if b == mark[f.matched] {
			f.matched++
		}
		if f.matched == len(mark) {
			f.matched = 0
			f.pasting = !f.pasting
			if !f.pasting {
				out = append(out, f.replaced()...)
			}
		}
	}
	// The decoder reads one byte too many after the 8-bit form of such a report, and the
	// app would end if there is none. So sequences without a meaning take the place of the
	// position. The app ignores them if the two bytes are text: ě ends with 0x9B, too.
	if report > 0 && len(out) < report+4 {
		out = slices.Insert(out, report, []byte("\x1b[z\x1b[z")...)
	}
	return out
}

// reportAtEnd matches what the terminal reports of the mouse and the focus.
var reportAtEnd = regexp.MustCompile(`\x1b\[(<\d+;\d+;\d+[Mm]|[IO])$`)

const longestReport = 32

// dropReport takes a report out of the text of the paste, if one has just ended there.
// iTerm2 sends a long text in pieces, and reports in between, even within the end mark.
func (f *pasteFilter) dropReport() bool {
	end := f.text[max(0, len(f.text)-longestReport):]
	at := reportAtEnd.FindIndex(end)
	if at == nil {
		return false
	}
	f.text = f.text[:len(f.text)-len(end)+at[0]]
	f.matched = 0
	i := bytes.LastIndexByte(end[:at[0]], ansi.ESC)
	if i >= 0 && strings.HasPrefix(ansi.BracketedPasteEnd, string(end[i:at[0]])) {
		f.matched = at[0] - i
	}
	return true
}

// replaced keeps the text of a paste that is complete, and returns a paste of the
// character that stands for it. The start mark comes once more, because the decoder has
// missed the first one if that came too slowly or ended something else.
func (f *pasteFilter) replaced() string {
	text := strings.TrimSuffix(string(f.text), ansi.BracketedPasteEnd)
	f.text = nil
	return ansi.BracketedPasteStart + f.keep(strings.ToValidUTF8(text, "")) + ansi.BracketedPasteEnd
}

// inAnswer tells whether a character can be a part of an answer, which is in base64.
func inAnswer(b byte) bool {
	return 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || '0' <= b && b <= '9' || strings.IndexByte("+/=;", b) >= 0
}

// answered does the same with an answer.
func (f *pasteFilter) answered() string {
	selection, text, _ := strings.Cut(strings.TrimSuffix(string(f.text), "\x1b"), ";")
	f.text, f.before = nil, 0
	if decoded, err := base64.StdEncoding.DecodeString(text); err == nil {
		text = string(decoded)
	}
	char := base64.StdEncoding.EncodeToString([]byte(f.keep(text)))
	return answerStart + (selection + "c")[:1] + ";" + char + "\a"
}

// keep keeps a text for the app and returns the character that stands for it.
func (f *pasteFilter) keep(text string) string {
	f.count = (f.count + 1) % 1000 // the app does not read that many ahead
	if f.texts != nil {
		f.texts.Store(f.char(), text)
	}
	return string(f.char())
}

// char is the character of the last text, from an area for private use.
func (f *pasteFilter) char() rune {
	return '\U00100000' + f.count
}

// inputStream follows the input of the app, to tell where another app can go on with
// it: not within a paste, which is taken as a whole, and not within a key or a
// character. The zero value is ready to use.
type inputStream struct {
	pastes  pasteFilter     // the app reads its input through the same one
	decoder uv.EventDecoder // and with the same one
	rest    []byte          // the start of a key, a character or a report
	pasting bool            // for the decoder, which knows other forms of the marks
}

// track updates the state from the next piece of input.
func (in *inputStream) track(input []byte) {
	in.torn() // if so, the app still waits for the rest
	in.rest = append(in.rest, in.pastes.filter(input)...)
	in.scan(false)
}

// inPaste tells whether the app takes the next input for a part of a paste.
func (in *inputStream) inPaste() bool {
	return in.pastes.pasting || in.pasting
}

// torn tells whether the input has just stopped within a key, a character, the
// clipboard or the end mark of a paste.
func (in *inputStream) torn() bool {
	late := time.Since(in.pastes.last) > keyTimeout
	if late {
		in.scan(true)
	}
	return len(in.rest) > 0 || in.pastes.answering() || in.pastes.pasting && in.pastes.matched > 0 && !late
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
