// Package commandline defines process status and diagnostics shared by
// prompt-jail and prompt-jail-gateway.
package commandline

import (
	"errors"
	"fmt"
	"io"
	"runtime/debug"
	"strconv"
	"unicode/utf8"

	"github.com/spf13/pflag"

	"github.com/grauzone-labs/prompt-jail/internal/terminal"
)

// Exit codes for the prompt-jail programs.
const (
	ExitOK         = 0
	ExitFailure    = 1
	ExitUsage      = 2
	ExitInterrupt  = 130 // SIGINT, including Ctrl-C and Ctrl-Break on Windows
	ExitTerminated = 143 // SIGTERM
)

// BugReport directs users to the project's issue tracker.
const BugReport = "This is a bug in prompt-jail. Please report it at https://github.com/grauzone-labs/prompt-jail/issues"

// ReportPanic prints a panic diagnostic and its stack. status can give
// additional context about what happened to the program.
func ReportPanic(w io.Writer, program string, cause any, status string) {
	if status != "" {
		status += " "
	}
	fmt.Fprintf(w, "%s: internal error: %s\n%s%s with the lines below.\n%s",
		program, terminal.Line(fmt.Sprint(cause)), status, BugReport, terminal.Text(string(debug.Stack())))
}

// OptionProblem describes an error originating from pflag. A false result
// means the error comes from another part of the command.
func OptionProblem(err error) (string, bool) {
	var (
		unknown       *pflag.NotExistError
		valueRequired *pflag.ValueRequiredError
		invalidValue  *pflag.InvalidValueError
		invalidSyntax *pflag.InvalidSyntaxError
	)
	switch {
	case errors.As(err, &unknown):
		option := "--" + unknown.GetSpecifiedName()
		if letters := unknown.GetSpecifiedShortnames(); letters != "" {
			// pflag reports the shorthand starting at the unknown letter.
			_, size := utf8.DecodeRuneInString(letters)
			option = "-" + letters[:size]
		}
		return fmt.Sprintf("unknown option %q", option), true
	case errors.As(err, &valueRequired):
		return fmt.Sprintf("option --%s needs a value", valueRequired.GetFlag().Name), true
	case errors.As(err, &invalidValue):
		return fmt.Sprintf("invalid value %q for option --%s: %s",
			invalidValue.GetValue(), invalidValue.GetFlag().Name, optionValueHint(invalidValue)), true
	case errors.As(err, &invalidSyntax):
		return fmt.Sprintf("invalid option %q", invalidSyntax.GetSpecifiedFlag()), true
	}
	return "", false
}

// optionValueHint keeps the option's own guidance or translates strconv
// errors from built-in boolean and number options.
func optionValueHint(invalidValue *pflag.InvalidValueError) string {
	var notParsed *strconv.NumError
	if errors.As(invalidValue, &notParsed) {
		switch notParsed.Func {
		case "ParseBool":
			return `use "true" or "false"`
		case "ParseInt", "Atoi":
			return "use a whole number"
		case "ParseUint":
			return "use a whole number that is not negative"
		case "ParseFloat":
			return "use a number"
		}
	}
	return errors.Unwrap(invalidValue).Error()
}
