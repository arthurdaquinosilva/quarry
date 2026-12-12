// Package safe makes text from a database fit to draw. Values, names and
// comments come from whoever wrote to the database, and a terminal obeys
// escape sequences in what it prints: an ESC in a customer's name could
// move the cursor, retitle the window or worse. Everything from a database
// passes through Line or Text before it reaches the screen.
package safe

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxLen is the longest text kept for one value, in bytes; longer values
// are cut and end in "…". A cell never needs more, and a result keeps every
// value it shows.
const MaxLen = 64 << 10

// Line returns s on one line: a newline becomes ↵, a tab a space, and
// every other control character, invalid byte and bidirectional override
// becomes a visible stand-in, so nothing in s can steer the terminal or
// reorder what is drawn around it.
func Line(s string) string { return clean(s, false) }

// Text is Line, but keeps newlines, for a value shown in full on several
// lines.
func Text(s string) string { return clean(s, true) }

// Needs reports whether Line would change s; most values are plain and
// need no copy.
func Needs(s string) bool {
	if len(s) > MaxLen {
		return true
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 || c == 0x7f || c >= 0x80 {
			return true // ASCII control, or not ASCII: look closer
		}
	}
	return false
}

func clean(s string, keepNL bool) string {
	if !Needs(s) {
		return s
	}
	var b strings.Builder
	b.Grow(min(len(s), MaxLen) + 8)
	for i := 0; i < len(s); {
		if b.Len() >= MaxLen {
			b.WriteString("…")
			break
		}
		r, w := utf8.DecodeRuneInString(s[i:])
		i += w
		switch {
		case r == utf8.RuneError && w == 1:
			b.WriteRune('�')
		case r == '\n':
			if keepNL {
				b.WriteByte('\n')
			} else {
				b.WriteRune('↵')
			}
		case r == '\r':
			if !keepNL {
				b.WriteRune('↵')
			}
			if i < len(s) && s[i] == '\n' {
				i++ // \r\n is one line break
				if keepNL {
					b.WriteByte('\n')
				}
			}
		case r == '\t':
			b.WriteString(" ")
		case r == 0x1b:
			b.WriteRune('␛')
		case r < 0x20:
			b.WriteRune(0x2400 + r) // the control pictures: ␀ ␁ …
		case r == 0x7f:
			b.WriteRune('␡')
		case unicode.Is(unicode.Cc, r), isBidi(r), unicode.Is(unicode.Cf, r) && r != 0x200d:
			b.WriteRune('�') // C1 controls, overrides, invisible formatting (not ZWJ, which emoji use)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// isBidi reports the characters that reorder the text around them.
func isBidi(r rune) bool {
	return r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 || r == 0x200e || r == 0x200f || r == 0x061c
}
