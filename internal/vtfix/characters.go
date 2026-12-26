package vtfix

import (
	"bytes"
	"math/bits"
	"unicode/utf8"
)

// WholeCharacters replaces broken UTF-8 characters, such as those of a program that
// writes Latin-1, with U+FFFD. The parser of the emulator takes as many bytes as the
// first one announces, even if they are other text, a line break or a sequence.
//
// The same goes for the bytes 80 to 9F, which it takes for controls: 9D is a letter in
// Windows-1250, but begins a string that swallows the text behind it. Terminals know
// these controls only if they are encoded in UTF-8, too. Two stay as they are: 9C, which
// ends strings, and 90 in front of a sixel image.
func WholeCharacters(output []byte) []byte {
	if utf8.Valid(output) {
		return output
	}
	whole := make([]byte, 0, len(output)+len(output)/2)
	for len(output) > 0 {
		r, n := utf8.DecodeRune(output)
		if r == utf8.RuneError && n == 1 && output[0] != 0x9C && !beginsSixel(output) {
			// The first byte has as many leading ones as the character has bytes. Nothing
			// belongs to C0, C1 and F5 to FF, which begin no character.
			for !utf8.FullRune(output[:1]) && n < bits.LeadingZeros8(^output[0]) && n < len(output) && !utf8.RuneStart(output[n]) {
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

func beginsSixel(output []byte) bool {
	return output[0] == 0x90 && bytes.HasPrefix(bytes.TrimLeft(output[1:], SixelParams), []byte("q"))
}

// SixelParams are the characters that can stand between the DCS and the q of an image.
const SixelParams = "0123456789;"
