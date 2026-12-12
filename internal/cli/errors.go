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

// detailedError carries a failure code, a summary and its detail lines.
// A zero code inherits the cause's classification.
type detailedError struct {
	code           errorCode
	summary        string
	details        []string
	introducesList bool
	cause          error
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

// printWarning writes a warning for a successful text result.
func printWarning(stderr io.Writer, message string) {
	fmt.Fprintf(stderr, "prompt-jail: warning: %s\n", terminal.Line(message))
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

// errorCode indexes the error-code table. Only the names are part
// of the JSON contract (JSON output ADR 0024).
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
}{
	codeUsage:                {name: "usage", meaning: "The command line was not understood."},
	codeCheckFailed:          {name: "check_failed", meaning: "A check could not determine a prerequisite's status."},
	codeNoChecks:             {name: "no_checks", meaning: "No checks are available for this selection."},
	codeRepairFailed:         {name: "repair_failed", meaning: "An automatic fix failed."},
	codePrerequisitesUnmet:   {name: "prerequisites_unmet", meaning: "A prerequisite still needs attention after setup."},
	codeConfirmationRequired: {name: "confirmation_required", meaning: "Setup cannot ask for confirmation."},
	codeCancelled:            {name: "cancelled", meaning: "Setup was declined or the answer was unusable."},
	codeInterrupted:          {name: "interrupted", meaning: "A signal stopped the command."},
	codeDefinitionInvalid:    {name: "definition_invalid", meaning: "The definition has errors."},
	codeFileUnreadable:       {name: "file_unreadable", meaning: "The definition could not be read."},
	codeDryRunUnsupported:    {name: "dry_run_unsupported", meaning: "The command could not honor or verify --dry-run."},
	codeInternal:             {name: "internal", meaning: "Other failures, including download and output errors."},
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

// internalBug reports a violated CLI invariant and explains how to report it.
func internalBug(message string) error {
	return &detailedError{code: codeInternal, summary: message + ". " + commandline.BugReport}
}

// withCode classifies a failure without changing the existing diagnostic.
func withCode(code errorCode, err error) error {
	failure := &detailedError{code: code, summary: err.Error(), cause: err}
	if detail, ok := errors.AsType[*detailedError](err); ok {
		failure.details = detail.details
		failure.introducesList = detail.introducesList
	}
	return failure
}

// classifiedFailure holds the decisions shared by text and JSON (JSON output ADR 0024).
type classifiedFailure struct {
	code   errorCode
	status int
	detail *detailedError
	usage  *usageError
}

// classifyFailure takes details from the outermost diagnostic. An interrupt
// or usage error takes priority over any code supplied by the command.
func classifyFailure(err error) classifiedFailure {
	failure := classifiedFailure{code: codeInternal, status: commandline.ExitFailure}
	failure.detail, _ = errors.AsType[*detailedError](err)
	if interrupted, ok := errors.AsType[*interruption](err); ok {
		failure.code, failure.status = codeInterrupted, interrupted.status
		return failure
	}
	if usage, ok := errors.AsType[*usageError](err); ok {
		failure.code, failure.status, failure.usage = codeUsage, commandline.ExitUsage, usage
		return failure
	}
	// A wrapper can explain the cause without replacing its code.
	current := failure.detail
	for current != nil && current.code == codeUnset {
		current, _ = errors.AsType[*detailedError](current.cause)
	}
	if current != nil {
		failure.code = current.code
	}
	return failure
}

// describeFailure renders the selected diagnostic and any report guidance.
func describeFailure(format outputFormat, err error) (diagnostic, int) {
	failure := classifyFailure(err)
	problem := diagnostic{Code: errorCodes[failure.code].name, Message: err.Error(), Details: []string{}}
	var guidance reportGuidance
	if failed, ok := errors.AsType[*failedReport](err); ok {
		if report, ok := failed.report.(reportWithGuidance); ok {
			guidance = report.failureGuidance(failure.code)
		}
	}
	if detail := failure.detail; detail != nil {
		problem.Details = append(problem.Details, detail.details...)
		if format == formatText && detail.introducesList && len(detail.details) != 0 {
			problem.Message += ":"
		}
	} else if usage := failure.usage; usage != nil && format == formatText {
		problem.usage = fmt.Sprintf("Run %q for usage.", usage.helpCommand)
	}
	if format == formatText {
		problem.addSentence(guidance.textReference)
	}
	problem.addSentence(guidance.nextStep)
	return problem, failure.status
}

// addSentence separates guidance from the preceding message without
// changing punctuation that came from the underlying error.
func (d *diagnostic) addSentence(sentence string) {
	if sentence == "" {
		return
	}
	if d.Message != "" {
		if strings.IndexByte(".!?:", d.Message[len(d.Message)-1]) < 0 {
			d.Message += "."
		}
		d.Message += " "
	}
	d.Message += sentence
}
