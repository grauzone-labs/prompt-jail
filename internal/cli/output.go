package cli

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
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
	encoded, err := encodeResult(r)
	if err != nil {
		return err
	}
	_, err = w.Write(harmlessJSON(encoded))
	return err
}

// encodeJSON uses the same compact encoding for reports and diagnostics.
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

// A reportWithGuidance supplies optional sentences for the diagnostic.
// Only text can refer to an earlier report. Next steps apply in both modes.
type reportWithGuidance interface {
	result
	failureGuidance(errorCode) reportGuidance
}

type reportGuidance struct {
	textReference string
	nextStep      string
}

// encodeResult accepts only objects that leave the error field free.
// Keep the original bytes so a failure preserves field order and numbers.
func encodeResult(r result) ([]byte, error) {
	// Decode just the reserved key. An optional field can appear only on
	// some runs, and even an explicit null would collide with a failure.
	var fields *struct {
		Error json.RawMessage `json:"error,case:strict"`
	}
	encoded, err := encodeJSON(r)
	if err != nil || json.Unmarshal(encoded, &fields) != nil || fields == nil {
		return nil, errors.New("report omitted because it could not be encoded as a JSON object. " + commandline.BugReport)
	}
	if fields.Error != nil {
		return nil, errors.New(`report omitted because it uses the reserved "error" field. ` + commandline.BugReport)
	}
	return encoded, nil
}

// publishJSONFailure writes one failure document and returns its exit status.
// If a malformed report cannot be included, keep the original diagnostic
// and status and explain the missing report in the error details.
func publishJSONFailure(stdout io.Writer, cause error) int {
	problem, status := describeFailure(formatJSON, cause)
	var report jsontext.Value
	var failed *failedReport
	if errors.As(cause, &failed) {
		var reportErr error
		report, reportErr = encodeResult(failed.report)
		if reportErr != nil {
			problem.Details = append(problem.Details, reportErr.Error())
		}
	}
	// Embed the validated object without decoding its numbers or changing
	// the order of its fields. A nil report adds no fields.
	encoded, err := encodeJSON(struct {
		Error  diagnostic     `json:"error"`
		Report jsontext.Value `json:",embed"`
	}{Error: problem, Report: report})
	if err != nil {
		return commandline.ExitFailure
	}
	if _, err := stdout.Write(harmlessJSON(encoded)); err != nil {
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
