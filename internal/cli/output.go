package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"unicode/utf16"

	"github.com/grauzone-labs/prompt-jail/internal/terminal"
)

// result is what a command reports on success. Its text form is for people;
// its JSON form, an object, is for scripts.
//
// The fields of a result keep every value as it is; harmlessJSON makes the
// JSON form safe to print. The text method passes each value that
// prompt-jail did not write itself through terminal.Line before it puts the
// value on a line, as versionResult does.
type result interface {
	text() string
}

// print writes a command's result to w in the format the user asked for.
func (o *globalOptions) print(w io.Writer, r result) error {
	if o.output != formatJSON {
		_, err := fmt.Fprintln(w, terminal.Text(r.text()))
		return err
	}
	return printJSON(w, r)
}

func printJSON(w io.Writer, r any) error {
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

// printReport writes a text report with a blank line before the next message.
func printReport(w io.Writer, r result) error {
	_, err := fmt.Fprintf(w, "%s\n\n", terminal.Text(r.text()))
	return err
}

// Keep the report with its failure until run knows the final outcome.
type failedReport struct {
	error
	report result
}

func (r *failedReport) Unwrap() error { return r.error }

type failureDocument struct {
	Error failure `json:"error"`
}

func printJSONFailure(stdout io.Writer, err error) error {
	problem := failureDocument{describeFailure(err)}
	if failed, ok := err.(*failedReport); ok {
		// Embed the report so its fields keep their success names and types.
		switch report := failed.report.(type) {
		case doctorResult:
			return printJSON(stdout, struct {
				doctorResult
				failureDocument
			}{report, problem})
		case setupPlan:
			return printJSON(stdout, struct {
				setupPlan
				failureDocument
			}{report, problem})
		case setupResult:
			return printJSON(stdout, struct {
				setupResult
				failureDocument
			}{report, problem})
		}
	}
	return printJSON(stdout, problem)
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
