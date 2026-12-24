// Package ttyprobe asks the terminal what it can do. What the user types meanwhile
// comes in between the answers. It is kept, because it is meant for the session.
//
// The time is limited without relying on Go read deadlines, which inherited
// terminal descriptors may not support.
package ttyprobe

import (
	"bytes"
	"os"
	"regexp"
	"slices"
	"time"

	"github.com/charmbracelet/x/ansi"
	"golang.org/x/sys/unix"
)

// maxAnswer is longer than any answer that may come in pieces.
const maxAnswer = 1024

var (
	// restTimeout is how long the rest of an answer may take that has begun in time.
	restTimeout = 50 * time.Millisecond

	// latest is how long after the last question answers may come, on a slow connection.
	// Later on, what looks like one is a key: ESC[1;2R is Shift+F3, too.
	latest = 5 * time.Second
)

type question struct {
	pattern *regexp.Regexp
	answer  []byte
}

var (
	typed   []byte      // what has come in and is no answer
	missing []*question // not answered yet
	asked   time.Time   // when the last question was put
)

// Ask puts a question to a terminal in raw mode. It returns what matches the pattern of
// the answer, or nil if that does not come in time. All else is left for Typed.
func Ask(in, out *os.File, text, pattern string, timeout time.Duration) []byte {
	if _, err := out.WriteString(text); err != nil {
		return nil
	}
	asked = time.Now()
	q := &question{pattern: regexp.MustCompile(pattern)}
	missing = append(missing, q)
	buf := make([]byte, 4096)
	for q.answer == nil {
		wait := timeout - time.Since(asked)
		if wait <= 0 && begun() {
			wait += restTimeout
		}
		if wait <= 0 {
			break
		}
		poll := []unix.PollFd{{Fd: int32(in.Fd()), Events: unix.POLLIN}}
		n, err := unix.Poll(poll, int((wait+time.Millisecond-1)/time.Millisecond))
		if err == unix.EINTR || err == nil && n == 0 {
			continue
		}
		if err != nil || poll[0].Revents&unix.POLLIN == 0 {
			break
		}
		if n, err = unix.Read(int(in.Fd()), buf); err != nil || n == 0 {
			break
		}
		take(buf[:n])
	}
	return q.answer
}

// Typed returns what the user has typed during the questions, followed by input that
// has been read since then. Answers that are late are not in there.
func Typed(input []byte) []byte {
	if len(missing)+len(typed) == 0 {
		return input
	}
	take(input)
	all := typed
	typed = nil
	return all
}

// take adds input to what is typed, without the answers that are complete with it.
func take(input []byte) {
	if time.Since(asked) > latest {
		missing = nil
	}
	from := max(0, len(typed)-maxAnswer)
	typed = append(typed, input...)
	missing = slices.DeleteFunc(missing, func(q *question) bool {
		at := q.pattern.FindIndex(typed[from:])
		if at == nil {
			return false
		}
		q.answer = bytes.Clone(typed[from+at[0] : from+at[1]])
		typed = slices.Delete(typed, from+at[0], from+at[1])
		return true
	})
}

// begun tells whether the input ends within a sequence, which may be an answer.
func begun() bool {
	i := bytes.LastIndexByte(typed, ansi.ESC)
	if i < 0 {
		return false
	}
	_, _, _, state := ansi.DecodeSequence(typed[i:], ansi.NormalState, nil)
	return state != ansi.NormalState
}
