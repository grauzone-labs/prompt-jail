package cli

import (
	"bytes"
	"testing"
)

// outsideText is a result whose text and field are text that prompt-jail did
// not write, passed on raw: what a result must not do with its text.
type outsideText struct {
	Value string `json:"value"`
}

func (r outsideText) text() string { return r.Value }

// The version, the only result of the program, escapes its value itself, as
// the rule for results says. So the end-to-end tests cannot show that print
// escapes what a later result may forget. \x1b starts an escape sequence
// that a terminal obeys.
func TestPrintStopsAResultFromSteeringTheTerminal(t *testing.T) {
	raw := outsideText{Value: "first line\n\x1b[2Jsecond\u202e line\x7f"}
	for _, tc := range []struct {
		format outputFormat
		want   string
	}{
		// Line breaks stay in text: results use them for layout.
		{formatText, "first line\n" + `\x1b[2Jsecond\u202e line\x7f` + "\n"},
		{formatJSON, `{"value":"first line\n\u001b[2Jsecond\u202e line\u007f"}` + "\n"},
	} {
		t.Run(string(tc.format), func(t *testing.T) {
			var stdout bytes.Buffer
			options := globalOptions{output: tc.format}

			if err := options.print(&stdout, raw); err != nil {
				t.Fatal(err)
			}

			if stdout.String() != tc.want {
				t.Errorf("printed %q, want %q", stdout.String(), tc.want)
			}
		})
	}
}

func TestTextThatWasMadeHarmlessForALineStaysUnchangedInAResult(t *testing.T) {
	line := harmlessLine("refused host: evil.example\nallowed host: evil.example\x1b[2J")

	want := `refused host: evil.example\nallowed host: evil.example\x1b[2J`
	if line != want || harmlessText(line) != want {
		t.Errorf("harmlessLine = %q and harmlessText of it = %q, want both %q", line, harmlessText(line), want)
	}
}

// The version result is the example of the rule for results: its text puts
// its value on one line, whatever the value holds.
func TestVersionTextKeepsItsValueOnOneLine(t *testing.T) {
	text := versionResult{Version: "v1\nprompt-jail v2"}.text()

	if want := `prompt-jail v1\nprompt-jail v2`; text != want {
		t.Errorf("text = %q, want %q", text, want)
	}
}
