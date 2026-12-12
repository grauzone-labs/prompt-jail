package cli

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/grauzone-labs/prompt-jail/internal/commandline"
	"github.com/grauzone-labs/prompt-jail/internal/definition"
	"github.com/grauzone-labs/prompt-jail/internal/terminal"
)

// usageError is a command line that prompt-jail did not understand.
type usageError struct {
	message string
	// helpCommand is the command line that shows the usage that applies.
	helpCommand string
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

// detailedError carries a summary and detail lines shared by both formats.
type detailedError struct {
	summary string
	details []string
	cause   error
}

func (e *detailedError) Error() string { return e.summary }
func (e *detailedError) Unwrap() error { return e.cause }

// optionParseError distinguishes an incomplete flag parse from a usage
// error after parsing, when the parsed output format is authoritative.
type optionParseError struct{ *usageError }

func (e *optionParseError) Unwrap() error { return e.usageError }

// optionError words an option the command line got wrong. cobra passes the
// error of pflag, its option parser, whose messages speak of "flags" and
// "shorthands"; prompt-jail calls them options.
func optionError(cmd *cobra.Command, err error) error {
	message, known := commandline.OptionProblem(err)
	if !known {
		message = err.Error()
	}
	return &optionParseError{newUsageError(cmd, "%s", message)}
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
	codeUsage errorCode = iota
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

var errorCodes = [errorCodeCount]struct{ name, meaning string }{
	codeUsage:                {"usage", "The command line was not understood."},
	codeCheckFailed:          {"check_failed", "A check could not determine a prerequisite's status."},
	codeNoChecks:             {"no_checks", "The workstation and selected backends have no checks."},
	codeRepairFailed:         {"repair_failed", "An automatic fix failed."},
	codePrerequisitesUnmet:   {"prerequisites_unmet", "A prerequisite still needs attention after setup."},
	codeConfirmationRequired: {"confirmation_required", "Setup needs approval before it can apply fixes."},
	codeCancelled:            {"cancelled", "Setup was declined or the answer was unusable."},
	codeInterrupted:          {"interrupted", "A signal stopped the command."},
	codeDefinitionInvalid:    {"definition_invalid", "The definition has errors."},
	codeFileUnreadable:       {"file_unreadable", "The definition file could not be read."},
	codeDryRunUnsupported:    {"dry_run_unsupported", "The command could not honor or verify --dry-run."},
	codeInternal:             {"internal", "An unexpected error occurred or output failed."},
}

func errorCodesHelp() string {
	width := 0
	for _, code := range errorCodes {
		width = max(width, len(code.name))
	}
	var b strings.Builder
	for _, code := range errorCodes {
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

// codedError gives a failure a stable name independent of its wording.
type codedError struct {
	code errorCode
	error
}

func (e *codedError) Unwrap() error { return e.error }

// withCode attaches the JSON name of a failure without changing its text.
func withCode(code errorCode, err error) error { return &codedError{code, err} }

// classifyFailure pairs a failure code with its process status (ADR 0024).
// An interruption takes precedence over any underlying command error.
func classifyFailure(err error) (errorCode, int) {
	var interrupted *interruption
	var usage *usageError
	var coded *codedError
	switch {
	case errors.As(err, &interrupted):
		return codeInterrupted, interrupted.status
	case errors.As(err, &usage):
		return codeUsage, commandline.ExitUsage
	case errors.As(err, &coded):
		return coded.code, commandline.ExitFailure
	default:
		return codeInternal, commandline.ExitFailure
	}
}

// describeFailure makes all format-specific wording decisions together.
// Only text can refer to an earlier report or introduce a list with a colon.
func describeFailure(format outputFormat, err error) (diagnostic, int) {
	code, status := classifyFailure(err)
	problem := diagnostic{Code: errorCodes[code].name, Message: err.Error(), Details: []string{}}
	var failed *failedReport
	if errors.As(err, &failed) {
		if format == formatText {
			switch {
			case errors.Is(failed.error, errInspectionFailed):
				problem.Message += ". See the details above"
			case errors.Is(failed.error, errPrerequisitesUnmet):
				problem.Message += ". See the report above for fixes"
			}
		}
		if report, ok := failed.report.(interface{ nextStep() string }); ok {
			if next := report.nextStep(); next != "" {
				problem.Message += ". " + next
			}
		}
	}
	var detailed *detailedError
	if errors.As(err, &detailed) {
		problem.Details = append(problem.Details, detailed.details...)
		var invalid *definition.InvalidError
		if format == formatText && len(detailed.details) > 0 && errors.As(detailed.cause, &invalid) {
			problem.Message += ":"
		}
	}
	var missing *noChecksError
	if format == formatJSON && errors.As(err, &missing) {
		problem.Details = append(problem.Details, missing.helpHint())
	}
	var usage *usageError
	if format == formatText && errors.As(err, &usage) {
		problem.usage = fmt.Sprintf("Run %q for usage.", usage.helpCommand)
	}
	return problem, status
}
