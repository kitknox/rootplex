package wire

import (
	"strings"
	"unicode"
)

// DisplayLine keeps untrusted metadata within a single terminal field.
// Apply it at a display boundary, never to pane bytes or structured data.
func DisplayLine(s string) string {
	return strings.Map(displayRune, s)
}

// DisplayText preserves intentional line and column breaks in formatted text.
func DisplayText(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' {
			return r
		}
		return displayRune(r)
	}, s)
}

func displayRune(r rune) rune {
	if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' || unicode.Is(unicode.Bidi_Control, r) {
		return ' '
	}
	return r
}
