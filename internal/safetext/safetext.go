// Package safetext makes text that igor did not write safe to show in a
// terminal.
package safetext

import (
	"strings"
	"unicode"
)

// Clean makes text safe to draw. Everything shown that igor did not write
// itself goes through here: a tool's result can hold bytes from any file or web
// page, and an escape sequence in it could move the cursor, recolour the screen
// or hide what follows. Such characters are shown as visible symbols instead of
// being removed, so that nothing can pretend not to be there.
func Clean(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ReplaceAll(s, "\r\n", "\n") {
		switch {
		case r == '\n':
			b.WriteByte('\n')
		case r == '\t':
			b.WriteString("    ")
		case r < 0x20:
			b.WriteRune(0x2400 + r) // the symbol for that control character
		case r == 0x7f:
			b.WriteRune('␡')
		case r == 0x200c, r == 0x200d, r == 0xfe0e, r == 0xfe0f, r == 0xad, r == 0xfeff:
			// These join or vary their neighbours and show nothing themselves.
			// Terminals disagree on how wide the outcome is, which would
			// garble the line.
		case unicode.IsPrint(r):
			b.WriteRune(r)
		case r == 0x3000:
			b.WriteString("  ") // twice as wide as other spaces
		case unicode.IsSpace(r):
			b.WriteByte(' ')
		default:
			b.WriteRune(unicode.ReplacementChar)
		}
	}
	return b.String()
}
