package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// result is what a command reports on success. Its text form is for people;
// its JSON form, an object, is for scripts.
//
// The fields of a result keep every value as it is; harmlessJSON makes the
// JSON form safe to print. The text method passes each value that
// prompt-jail did not write itself through harmlessLine before it puts the
// value on a line, as versionResult does.
type result interface {
	text() string
}

// print writes a command's result to w in the format the user asked for.
func (o *globalOptions) print(w io.Writer, r result) error {
	if o.output != formatJSON {
		_, err := fmt.Fprintln(w, harmlessText(r.text()))
		return err
	}
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	// Keep <, > and & readable; the output is not embedded in HTML.
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(r); err != nil {
		return err
	}
	_, err := w.Write(harmlessJSON(encoded.Bytes()))
	return err
}

// Results and error messages can carry text that prompt-jail did not write,
// such as a name from the command line or, later, a host name an agent tried
// to reach. A terminal obeys control characters in such text: they can move
// the cursor, hide or recolour output, or reorder what is shown. The three
// functions below replace every such character with a visible escape like
// \x1b or \u202e.

// harmlessText stops a result's text from steering the terminal. Line
// breaks and tabs stay, because results use them for layout. It can
// therefore not stop outside text from faking a line of the result: the
// text method of a result passes each outside value through harmlessLine
// before it puts the value on a line. harmlessText leaves what harmlessLine
// returned unchanged.
func harmlessText(s string) string {
	return escapeUnprintable(s, "\n\t")
}

// harmlessLine makes one line of text, such as an error message, safe to
// print. A line break is escaped too, so that outside text cannot fake a
// second line.
func harmlessLine(s string) string {
	return escapeUnprintable(s, "")
}

func escapeUnprintable(s, keep string) string {
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(&b, `\x%02x`, s[0]) // a byte that is not valid UTF-8
		case strconv.IsPrint(r) || strings.ContainsRune(keep, r):
			b.WriteRune(r)
		default:
			quoted := strconv.QuoteRuneToASCII(r) // such as '\x1b'
			b.WriteString(quoted[1 : len(quoted)-1])
		}
		s = s[size:]
	}
	return b.String()
}

// harmlessJSON makes encoded JSON safe to print without changing its
// meaning: it writes the characters a terminal could obey as \u escapes. The
// JSON encoder already escapes the ASCII control characters, but not DEL and
// not the control characters beyond ASCII. Outside of strings JSON is plain
// ASCII, so every character replaced here is inside a string.
func harmlessJSON(encoded []byte) []byte {
	var b bytes.Buffer
	for _, r := range string(encoded) {
		switch {
		case r < 0x7f || (r > 0x7f && strconv.IsPrint(r)):
			b.WriteRune(r)
		case r > 0xffff:
			high, low := utf16.EncodeRune(r)
			fmt.Fprintf(&b, `\u%04x\u%04x`, high, low)
		default:
			fmt.Fprintf(&b, `\u%04x`, r)
		}
	}
	return b.Bytes()
}
