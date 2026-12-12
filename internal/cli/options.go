package cli

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

// outputFormat is a value of the --output option.
type outputFormat string

const outputOption = "output"

const (
	formatText outputFormat = "text"
	formatJSON outputFormat = "json"
)

// String, Type and Set make outputFormat an option value that cobra can
// parse. Type names the kind of value; the help shows the word in backquotes
// in the option's description instead (see newRootCommandWithPrerequisites).

func (f *outputFormat) String() string { return string(*f) }

func (f *outputFormat) Type() string { return "format" }

// Set refuses every value but the known formats. Its error names the valid
// values and becomes the end of the "invalid value" message in optionError.
func (f *outputFormat) Set(value string) error {
	switch format := outputFormat(value); format {
	case formatText, formatJSON:
		*f = format
		return nil
	}
	return fmt.Errorf("use %q or %q", formatText, formatJSON)
}

// globalOptions are the options every command accepts.
type globalOptions struct {
	// dryRun asks a command to show what it would do and to change nothing.
	dryRun bool
	// dryRunWordsRead is how often cobra read a word of the command line as
	// the option --dry-run. checkDryRun compares it with the --dry-run words
	// the user typed.
	dryRunWordsRead int
	output          outputFormat
}

// dryRunOption is the option value of --dry-run: an on/off value that also
// counts how often it was set. cobra sets it once for every word of the
// command line that it reads as the option, in whichever step it reads that
// word: the words before the name of a command with the options of the
// command above, the rest with the options of the command that runs.
type dryRunOption struct{ options *globalOptions }

func (d dryRunOption) String() string { return strconv.FormatBool(d.options.dryRun) }

// Type tells cobra that the option is an on/off option, which the help
// shows without a value.
func (d dryRunOption) Type() string { return "bool" }

// Set returns the error of Go's strconv package for a value that is neither
// true nor false. The option diagnostic explains the accepted values.
func (d dryRunOption) Set(value string) error {
	on, err := strconv.ParseBool(value)
	if err != nil {
		return err
	}
	d.options.dryRun = on
	d.options.dryRunWordsRead++
	return nil
}

// beforeSeparator excludes arguments after a real separator. Keep "--" used by
// an option such as --backend. Consult the flag declarations for options
// that take a separate argument. Do not parse or change any option here.
func beforeSeparator(root *cobra.Command, args []string) []string {
	if !slices.Contains(args, "--") {
		return args
	}
	cmd, _, _ := root.Find(args)
	for i := 0; i < len(args); i++ {
		word := args[i]
		if word == "--" {
			return args[:i]
		}
		if name, ok := strings.CutPrefix(word, "--"); ok && !strings.Contains(name, "=") {
			if flag := cmd.Flag(name); flag != nil && flag.NoOptDefVal == "" {
				i++
			}
		}
	}
	return args
}

// recordParsedOutput replaces the raw guess only after cobra has parsed
// the options. Call before the action for a forced exit, and after ExecuteC
// for argument errors that bypass the pre-run hook. Both use the same flag.
func recordParsedOutput(cmd *cobra.Command, err error) {
	var usage *usageError
	if cmd.DisableFlagParsing || (errors.As(err, &usage) && usage.parseFailed) {
		return
	}
	root := cmd.Root()
	format := outputFormat(root.Flag(outputOption).Value.String())
	interruptStateFrom(root.Context()).recordOutput(format)
}

// A parse error can stop cobra before it reaches --output. This fallback
// chooses the diagnostic format only. Never use it to run a command.
func initialOutput(args []string) outputFormat {
	var value string
	for i, word := range args {
		if word == "--"+outputOption {
			value = ""
			if i+1 < len(args) {
				value = args[i+1]
			}
		} else if v, ok := strings.CutPrefix(word, "--"+outputOption+"="); ok {
			value = v
		}
	}
	if outputFormat(value) == formatJSON {
		return formatJSON
	}
	return formatText
}

// pflag silently skips the Go test runner's single-dash options. They are
// never options of prompt-jail, even when it runs under go test. Refuse
// every such word before the separator, including potential option values.
func rejectTestOptions(root *cobra.Command, args []string) error {
	for i, word := range args {
		if strings.HasPrefix(word, "-test.") {
			cmd, _, _ := root.Find(args[:i])
			name, _, _ := strings.Cut(word, "=")
			return newUsageError(cmd, "unknown option %q", name)
		}
	}
	return nil
}
