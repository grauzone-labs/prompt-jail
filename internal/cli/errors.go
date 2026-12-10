package cli

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// Exit codes of the prompt-jail process.
const (
	exitOK      = 0
	exitFailure = 1 // the command failed
	exitUsage   = 2 // the command line was not understood; nothing ran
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
func newUsageError(cmd *cobra.Command, format string, args ...any) error {
	return &usageError{
		message:     fmt.Sprintf(format, args...),
		helpCommand: cmd.CommandPath() + " --help",
	}
}

// optionError words an option the command line got wrong. cobra passes the
// error of pflag, its option parser, whose messages speak of "flags" and
// "shorthands"; prompt-jail calls them options.
func optionError(cmd *cobra.Command, err error) error {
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
			// A one-letter option such as -x. pflag reports the letters as
			// typed from the unknown one on; the letter may be longer than
			// one byte.
			_, size := utf8.DecodeRuneInString(letters)
			option = "-" + letters[:size]
		}
		return newUsageError(cmd, "unknown option %q", option)
	case errors.As(err, &valueRequired):
		return newUsageError(cmd, "option --%s needs a value", valueRequired.GetFlag().Name)
	case errors.As(err, &invalidValue):
		return newUsageError(cmd, "invalid value %q for option --%s: %s",
			invalidValue.GetValue(), invalidValue.GetFlag().Name, whatToUseInstead(invalidValue))
	case errors.As(err, &invalidSyntax):
		return newUsageError(cmd, "invalid option %q", invalidSyntax.GetSpecifiedFlag())
	}
	return newUsageError(cmd, "%v", err)
}

// whatToUseInstead ends the message for a value that an option refused. It
// is the error of the option's Set method, such as the one of outputFormat,
// except for on/off and number options: their errors come from Go's strconv
// package and are jargon.
func whatToUseInstead(invalidValue *pflag.InvalidValueError) string {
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

// isOptionError reports whether err is an error of pflag about an option
// that optionError has not worded yet.
func isOptionError(err error) bool {
	var (
		unknown       *pflag.NotExistError
		valueRequired *pflag.ValueRequiredError
		invalidValue  *pflag.InvalidValueError
		invalidSyntax *pflag.InvalidSyntaxError
		usage         *usageError
	)
	if err == nil || errors.As(err, &usage) {
		return false
	}
	return errors.As(err, &unknown) || errors.As(err, &valueRequired) ||
		errors.As(err, &invalidValue) || errors.As(err, &invalidSyntax)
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

// printError writes err, if any, to stderr, and for a command line that was
// not understood the help that applies.
func printError(stderr io.Writer, err error) {
	if err == nil {
		return
	}
	fmt.Fprintf(stderr, "prompt-jail: %s\n", harmlessLine(err.Error()))
	var usage *usageError
	if errors.As(err, &usage) {
		fmt.Fprintf(stderr, "Run %q for usage.\n", usage.helpCommand)
	}
}

// exitCode returns the exit code that reports err.
func exitCode(err error) int {
	var usage *usageError
	switch {
	case err == nil:
		return exitOK
	case errors.As(err, &usage):
		return exitUsage
	}
	return exitFailure
}
