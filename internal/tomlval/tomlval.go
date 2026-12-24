// Package tomlval reads and writes the values in termdesk's TOML files, which
// are parsed line by line.
package tomlval

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Unquote returns the text of the TOML value s, without a trailing comment.
// It accepts what people write by hand: an unquoted value ends at a # that
// follows a space (so #282C34 is a value), a string ends at the last quote
// before the comment, and only \", \\, \uXXXX and \UXXXXXXXX are escapes, as
// shell commands are full of other backslashes.
func Unquote(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}
	quote := s[0]
	if quote != '"' && quote != '\'' {
		for i := 1; i < len(s); i++ {
			if s[i] == '#' && (s[i-1] == ' ' || s[i-1] == '\t') {
				return strings.TrimSpace(s[:i])
			}
		}
		return s
	}
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			if quote == '"' {
				i++
			}
		case quote:
			if rest := strings.TrimSpace(s[i+1:]); rest != "" && rest[0] != '#' {
				continue
			}
			if quote == '"' {
				return unescape(s[1:i])
			}
			return s[1:i]
		}
	}
	if quote == '"' { // unterminated, or ends in a single backslash
		return unescape(strings.TrimSuffix(s[1:], `"`))
	}
	return s
}

func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var sb strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			digits := 0
			switch s[i+1] {
			case '\\', '"':
				i++
			case 'u':
				digits = 4
			case 'U':
				digits = 8
			}
			if end := i + 2 + digits; digits > 0 && end <= len(s) {
				if r, err := strconv.ParseUint(s[i+2:end], 16, 32); err == nil && utf8.ValidRune(rune(r)) {
					sb.WriteRune(rune(r))
					i = end - 1
					continue
				}
			}
		}
		sb.WriteByte(s[i])
	}
	return sb.String()
}

// Strings returns the elements of the TOML array s.
func Strings(s string) []string {
	s = strings.TrimPrefix(strings.TrimSpace(s), "[")
	var result []string
	add := func(item string) {
		if item = strings.TrimSpace(item); item != "" {
			result = append(result, Unquote(item))
		}
	}
	start := 0
	quote := byte(0)
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case quote != 0:
			if c == '\\' && quote == '"' {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == ',':
			add(s[start:i])
			start = i + 1
		case c == ']':
			add(s[start:i])
			return result
		}
	}
	add(s[start:])
	return result
}

// Quote returns s as a TOML string that Unquote turns back into s.
func Quote(s string) string {
	var sb strings.Builder
	sb.WriteByte('"')
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '"' || c == '\\':
			sb.WriteByte('\\')
			sb.WriteByte(c)
		case c < ' ' || c == 0x7f:
			fmt.Fprintf(&sb, `\u%04x`, c)
		default:
			sb.WriteByte(c)
		}
	}
	sb.WriteByte('"')
	return sb.String()
}
