package cli

import (
	"strings"

	"github.com/grauzone-labs/prompt-jail/internal/terminal"
)

// This file lays out the rows of the text form of a preview: it breaks a
// row before the terminal does.

// previewWidth is the number of columns a row of the text takes at most,
// the width of a small terminal. A terminal breaks a longer row itself, and
// the rest would then stand at the left margin without the mark of a
// free-form step, where it could pass for another row of the preview.
const previewWidth = 80

// previewRows collects the rows of the text form of a preview.
type previewRows struct {
	text strings.Builder
}

func (r *previewRows) blank() { r.text.WriteString("\n") }

// add writes text as one row that starts with first. Text that does not fit
// into previewWidth columns goes on with further rows that start with next.
// The text is made safe to print here, and no character of it is left out.
// Only a row without text ends where its mark or its number ends.
func (r *previewRows) add(first, next, text string) {
	prefix := first
	for _, part := range brokenInto(terminal.Line(text), previewWidth-len(first), previewWidth-len(next)) {
		if part == "" {
			prefix = strings.TrimRight(prefix, " ")
		}
		r.text.WriteString(prefix + part + "\n")
		prefix = next
	}
}

// words writes a paragraph that prompt-jail wrote itself, broken between
// its words, with prefix before every row.
func (r *previewRows) words(prefix, paragraph string) {
	row := prefix
	for _, word := range strings.Fields(paragraph) {
		if len(row) > len(prefix) && len(row)+len(word) > previewWidth {
			r.text.WriteString(strings.TrimRight(row, " ") + "\n")
			row = prefix
		}
		row += word + " "
	}
	r.text.WriteString(strings.TrimRight(row, " ") + "\n")
}

// brokenInto cuts text into parts: the first of at most first columns, the
// others of at most next columns each. It cuts in front of a run of spaces
// where the part has one and what follows fits into the next part, and in
// the middle of a word otherwise. No character is left out: a part that
// follows a cut in front of spaces starts with those spaces, so that a
// reader can tell such a cut from one in the middle of a word. It returns
// one empty part for an empty text.
//
// The walk keeps three things about the part it is in: where the part
// starts, how many columns it has used, and where its last run of spaces
// begins. A run at the very start of a part is no place to cut, because the
// part in front of the cut would be empty and the walk would never get on.
// That is also why the place of a run may be left over from the part
// before: it is then not behind the start of the new part, and is not used.
func brokenInto(text string, first, next int) []string {
	var parts []string
	start, used, width := 0, 0, first
	spaces, usedBeforeSpaces := -1, 0 // where the last run of spaces begins
	inSpaces := false
	for at, char := range text {
		if used+columns(char) > width {
			cut, carried := at, 0
			if spaces > start && used-usedBeforeSpaces+columns(char) <= next {
				cut, carried = spaces, used-usedBeforeSpaces
			}
			parts = append(parts, text[start:cut])
			start, used, width, usedBeforeSpaces = cut, carried, next, 0
		}
		if char == ' ' && !inSpaces {
			spaces, usedBeforeSpaces = at, used
		}
		inSpaces = char == ' '
		used += columns(char)
	}
	return append(parts, text[start:])
}

// columns is how many columns of a terminal char takes at most. Every
// character beyond ASCII counts as two: the wide characters of East Asia
// take two, and some terminals give two to others as well, such as Greek
// and Cyrillic letters. That is too many for most of them, which only makes
// a row shorter.
func columns(char rune) int {
	if char < 0x80 {
		return 1
	}
	return 2
}
