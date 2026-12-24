package vtfix

import (
	"math/bits"
	"unicode/utf8"
)

// WholeCharacters replaces broken UTF-8 characters, such as those of a program that
// writes Latin-1, with U+FFFD. The parser of the emulator takes as many bytes as the
// first one announces, even if they are other text, a line break or a sequence.
//
// The bytes 80 to 9F stay as they are: on their own they are controls.
func WholeCharacters(output []byte) []byte {
	if utf8.Valid(output) {
		return output
	}
	whole := make([]byte, 0, len(output)+len(output)/2)
	for len(output) > 0 {
		r, n := utf8.DecodeRune(output)
		if r == utf8.RuneError && n == 1 && output[0] >= 0xA0 {
			// The first byte has as many leading ones as the character has bytes.
			for n < bits.LeadingZeros8(^output[0]) && n < len(output) && !utf8.RuneStart(output[n]) {
				n++
			}
			whole = utf8.AppendRune(whole, utf8.RuneError)
		} else {
			whole = append(whole, output[:n]...)
		}
		output = output[n:]
	}
	return whole
}
