package cli

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/grauzone-labs/prompt-jail/internal/commandline"
	"github.com/grauzone-labs/prompt-jail/internal/terminal"
)

// usageError is a command line that prompt-jail did not understand.
type usageError struct {
	message string
	// helpCommand is the command line that shows the usage that applies.
	helpCommand string
	// parseFailed keeps the raw --output choice after an incomplete parse.
	parseFailed bool
}

func (e *usageError) Error() string { return e.message }

// newUsageError reports a command line that cmd did not understand. Text
// taken from the command line goes into the message with %q, which quotes it
// and escapes control characters.
func newUsageError(cmd *cobra.Command, format string, args ...any) *usageError {
	return &usageError{
		message:     fmt.Sprintf(format, args...),
		helpCommand: helpCommand(cmd.CommandPath()),
	}
}

// detailedError carries a failure code, its explanation and an optional
// command for further help. A zero code inherits the cause's classification.
type detailedError struct {
	code        errorCode
	summary     string
	details     []string
	helpCommand string
	cause       error
}

func (e *detailedError) Error() string { return e.summary }
func (e *detailedError) Unwrap() error { return e.cause }

// optionError words an option the command line got wrong. cobra passes the
// error of pflag, its option parser, whose messages speak of "flags" and
// "shorthands"; prompt-jail calls them options.
func optionError(cmd *cobra.Command, err error) error {
	message, known := commandline.OptionProblem(err)
	if !known {
		message = err.Error()
	}
	usage := newUsageError(cmd, "%s", message)
	usage.parseFailed = true
	return usage
}

// rootOptionError adds usage to pflag errors that Cobra returned directly.
func rootOptionError(cmd *cobra.Command, err error) error {
	var usage *usageError
	if errors.As(err, &usage) {
		return err
	}
	if _, known := commandline.OptionProblem(err); known {
		return optionError(cmd, err)
	}
	return err
}

// noArguments is the Args check of a command that takes no arguments.
func noArguments(cmd *cobra.Command, args []string) error {
	if len(args) > 0 {
		return newUsageError(cmd, "unexpected argument %q", args[0])
	}
	return nil
}

// unknownCommand reports name, which stands where parent expects one of its
// commands and was not read as one, and names the commands the user may have
// meant.
func unknownCommand(parent *cobra.Command, name string) error {
	if !parent.HasAvailableSubCommands() || isCommandOf(parent, name) {
		// parent takes no commands, or the name stands where no command is
		// read, as in "prompt-jail -- version".
		return newUsageError(parent, "unexpected argument %q", name)
	}
	var suggestions []string
	if name != "" {
		for _, suggestion := range parent.SuggestionsFor(name) {
			suggestions = append(suggestions, strconv.Quote(suggestion))
		}
	}
	if len(suggestions) == 0 {
		return newUsageError(parent, "unknown command %q", name)
	}
	return newUsageError(parent, "unknown command %q (did you mean %s?)", name, strings.Join(suggestions, " or "))
}

// isCommandOf reports whether name is a command of parent that the help lists.
func isCommandOf(parent *cobra.Command, name string) bool {
	for _, command := range parent.Commands() {
		if command.Name() == name && !command.Hidden {
			return true
		}
	}
	return false
}

// printError writes the text diagnostic and returns its exit status.
func printError(stderr io.Writer, err error) int {
	if err == nil {
		return commandline.ExitOK
	}
	problem, status := describeFailure(formatText, err)
	fmt.Fprintf(stderr, "prompt-jail: %s\n", terminal.Line(problem.Message))
	for _, detail := range problem.Details {
		fmt.Fprintf(stderr, "  %s\n", terminal.Line(detail))
	}
	if problem.usage != "" {
		fmt.Fprintln(stderr, terminal.Line(problem.usage))
	}
	return status
}

// errorCode indexes the catalogue. Only the names in errorCodes are part
// of the JSON contract (ADR 0024).
type errorCode uint8

const (
	codeUnset errorCode = iota
	codeUsage
	codeCheckFailed
	codeNoChecks
	codeRepairFailed
	codePrerequisitesUnmet
	codeConfirmationRequired
	codeCancelled
	codeInterrupted
	codeDefinitionInvalid
	codeFileUnreadable
	codeDryRunUnsupported
	codeInternal
	errorCodeCount
)

// The public codes run from codeUsage through codeInternal. Index zero
// is reserved for an error that inherits its classification from its cause.
var errorCodes = [errorCodeCount]struct {
	name, meaning string
	// Text mode introduces a definition's list of problems with a colon.
	detailSuffix string
}{
	codeUsage:                {name: "usage", meaning: "The command line was not understood."},
	codeCheckFailed:          {name: "check_failed", meaning: "A check could not determine a prerequisite's status."},
	codeNoChecks:             {name: "no_checks", meaning: "No checks are available for this selection."},
	codeRepairFailed:         {name: "repair_failed", meaning: "An automatic fix failed."},
	codePrerequisitesUnmet:   {name: "prerequisites_unmet", meaning: "A prerequisite still needs attention after setup."},
	codeConfirmationRequired: {name: "confirmation_required", meaning: "Setup cannot ask for confirmation."},
	codeCancelled:            {name: "cancelled", meaning: "Setup was declined or the answer was unusable."},
	codeInterrupted:          {name: "interrupted", meaning: "A signal stopped the command."},
	codeDefinitionInvalid:    {name: "definition_invalid", meaning: "The definition has errors.", detailSuffix: ":"},
	codeFileUnreadable:       {name: "file_unreadable", meaning: "The definition could not be read."},
	codeDryRunUnsupported:    {name: "dry_run_unsupported", meaning: "The command could not honor or verify --dry-run."},
	codeInternal:             {name: "internal", meaning: "An unexpected error occurred or output failed."},
}

func errorCodesHelp() string {
	width := 0
	for _, code := range errorCodes[codeUsage:] {
		width = max(width, len(code.name))
	}
	var b strings.Builder
	for _, code := range errorCodes[codeUsage:] {
		fmt.Fprintf(&b, "\n  %-*s  %s", width, code.name, code.meaning)
	}
	return b.String()
}

// diagnostic contains the message and detail lines ready for the selected
// output format. Only text diagnostics end with a separate usage line.
type diagnostic struct {
	Code    string   `json:"code"`
	Message string   `json:"message"`
	Details []string `json:"details"`
	usage   string
}

// withCode classifies a failure without changing the existing diagnostic.
func withCode(code errorCode, err error) error {
	failure := &detailedError{code: code, summary: err.Error(), cause: err}
	var detail *detailedError
	if errors.As(err, &detail) {
		failure.details = detail.details
		failure.helpCommand = detail.helpCommand
	}
	return failure
}

// classifyFailure pairs a failure code with its process status (ADR 0024).
// An interruption takes precedence over any underlying command error.
func classifyFailure(err error) (errorCode, int) {
	var interrupted *interruption
	var usage *usageError
	switch {
	case errors.As(err, &interrupted):
		return codeInterrupted, interrupted.status
	case errors.As(err, &usage):
		return codeUsage, commandline.ExitUsage
	}
	var failure *detailedError
	for errors.As(err, &failure) {
		if failure.code != codeUnset {
			return failure.code, commandline.ExitFailure
		}
		err = failure.cause
	}
	return codeInternal, commandline.ExitFailure
}

// describeFailure assembles the diagnostic for either output format.
func describeFailure(format outputFormat, err error) (diagnostic, int) {
	code, status := classifyFailure(err)
	problem := diagnostic{Code: errorCodes[code].name, Message: err.Error(), Details: []string{}}
	var guidance reportGuidance
	var failed *failedReport
	if errors.As(err, &failed) {
		if report, ok := failed.report.(reportWithGuidance); ok {
			guidance = report.failureGuidance(code)
		}
	}
	var detail *detailedError
	if errors.As(err, &detail) {
		problem.Details = append(problem.Details, detail.details...)
	}

	if format == formatJSON && detail != nil && detail.helpCommand != "" {
		problem.Details = append(problem.Details, fmt.Sprintf("See %q.", detail.helpCommand))
	}
	if format == formatText {
		if len(problem.Details) != 0 {
			problem.Message += errorCodes[code].detailSuffix
		}
		if guidance.textReference != "" {
			problem.Message += ". " + guidance.textReference
		}
		var usage *usageError
		if detail == nil && errors.As(err, &usage) {
			problem.usage = fmt.Sprintf("Run %q for usage.", usage.helpCommand)
		}
	}
	if guidance.nextStep != "" {
		problem.Message += ". " + guidance.nextStep
	}
	return problem, status
}
