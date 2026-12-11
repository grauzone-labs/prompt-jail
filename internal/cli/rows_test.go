package cli

import (
	"strings"
	"testing"
)

// A break leaves no character out, so that a reader can tell a break in
// front of a space from a break inside a word: "/var/cache /" and
// "/var/cache/" are two commands. That holds for the rows that are printed
// as well: only a row without any text is cut back to its mark.
func TestRowsOfAPreviewHoldEveryCharacterOfTheirText(t *testing.T) {
	var rows previewRows
	spaces := strings.Repeat(" ", 100)

	rows.add("!!    1  ", "!!       ", "a"+spaces+"b")
	rows.add("!!    2  ", "!!       ", "")

	want := "!!    1  a\n" +
		"!!       " + spaces[:71] + "\n" +
		"!!       " + spaces[71:] + "b\n" +
		"!!    2\n"
	if got := rows.text.String(); got != want {
		t.Errorf("rows:\n%q\nwant:\n%q", got, want)
	}
}

// The parts of a broken text add up to the text.
func TestBreakOfARowLeavesNoCharacterOut(t *testing.T) {
	for name, tc := range map[string]struct {
		text string
		want []string
	}{
		"in front of a space":         {"rm -rf /var/cache /", []string{"rm -rf", " /var/cache", " /"}},
		"inside a word":               {"rm -rf /var/cache/", []string{"rm -rf", " /var/cache/"}},
		"inside a word that is long":  {"rm /var/cache/apt/x", []string{"rm", " /var/cache/", "apt/x"}},
		"in front of a run of spaces": {"make    install", []string{"make", "    install"}},
		"inside a run of spaces":      {"a" + strings.Repeat(" ", 30) + "b", []string{"a", strings.Repeat(" ", 12), strings.Repeat(" ", 12), "      b"}},
		"before a wide character":     {"xxxxxxxxxxx語rest", []string{"xxxxxxxxxxx", "語rest"}},
		"nothing to break":            {"make", []string{"make"}},
		"empty":                       {"", []string{""}},
	} {
		t.Run(name, func(t *testing.T) {
			got := brokenInto(tc.text, 12, 12)

			if strings.Join(got, "") != tc.text {
				t.Errorf("the parts %q do not add up to the text %q", got, tc.text)
			}
			if strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Errorf("brokenInto(%q) = %q, want %q", tc.text, got, tc.want)
			}
		})
	}
}
