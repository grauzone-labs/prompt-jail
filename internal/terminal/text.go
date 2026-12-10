// Package terminal escapes characters that can move the cursor, change
// colours or reorder text on a terminal.
package terminal

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Line escapes control characters, including line breaks and tabs, so that
// a value is safe to include on one line of output.
func Line(s string) string {
	return escape(s, "")
}

// Text escapes control characters while preserving line breaks and tabs
// for layout. Format individual untrusted values with Line first.
func Text(s string) string {
	return escape(s, "\n\t")
}

func escape(s, keep string) string {
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(&b, `\x%02x`, s[0]) // one invalid UTF-8 byte
		case strconv.IsPrint(r) || strings.ContainsRune(keep, r):
			b.WriteRune(r)
		default:
			quoted := strconv.QuoteRuneToASCII(r) // for example, '\x1b'
			b.WriteString(quoted[1 : len(quoted)-1])
		}
		s = s[size:]
	}
	return b.String()
}
