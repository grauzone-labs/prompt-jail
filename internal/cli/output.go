package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"unicode/utf16"

	"github.com/grauzone-labs/prompt-jail/internal/commandline"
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
	encoded, err := encodeJSON(r)
	if err != nil {
		return err
	}
	_, err = w.Write(harmlessJSON(encoded))
	return err
}

// encodeJSON keeps the same character escaping for whole documents and
// report fields embedded as raw JSON in a failure.
func encodeJSON(r any) ([]byte, error) {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	// Keep <, > and & readable; the output is not embedded in HTML.
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(r); err != nil {
		return nil, err
	}
	return encoded.Bytes(), nil
}

// printReport writes a text report with a blank line before the next message.
func printReport(w io.Writer, r result) error {
	_, err := fmt.Fprintf(w, "%s\n\n", terminal.Text(r.text()))
	return err
}

// failedReport keeps the report with its failure until run knows the outcome.
type failedReport struct {
	error
	report result
}

func (r *failedReport) Unwrap() error { return r.error }

// failureFields keeps nested objects and large numbers intact. The top-level
// error field belongs to the CLI, even when a report also contains errors.
func failureFields(err error) (map[string]json.RawMessage, error) {
	fields := make(map[string]json.RawMessage)
	var failed *failedReport
	if !errors.As(err, &failed) {
		return fields, nil
	}
	encoded, encodeErr := encodeJSON(failed.report)
	if encodeErr != nil || json.Unmarshal(encoded, &fields) != nil || fields == nil {
		return nil, errors.New("internal error. The report could not be encoded as a JSON object. " + commandline.BugReport)
	}
	if _, found := fields["error"]; found {
		return nil, errors.New(`internal error. The report uses the reserved "error" field. ` + commandline.BugReport)
	}
	return fields, nil
}

// printJSONFailure returns the status of the failure it actually prints.
// Handle an invalid report before writing any part of the document.
func printJSONFailure(stdout io.Writer, err error) int {
	document, reportErr := failureFields(err)
	if reportErr != nil {
		document = make(map[string]json.RawMessage)
		err = reportErr
	}
	code, status := classifyFailure(err)
	problem, encodeErr := encodeJSON(describeFailure(code, err))
	if encodeErr != nil {
		return commandline.ExitFailure
	}
	document["error"] = problem
	if printJSON(stdout, document) != nil {
		return commandline.ExitFailure
	}
	return status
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
