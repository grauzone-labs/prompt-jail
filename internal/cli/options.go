package cli

import (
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

// scanEarlyOptions handles the two raw-word rules that must work even
// when cobra cannot parse the command. The first -test. word is an error
// because pflag silently skips Go test flags. Keep scanning for the last
// --output before the separator, even after an error. This fallback format
// affects diagnostics only. The independent dry-run guard needs cobra's
// actual parse and must retain the full original command line.
func scanEarlyOptions(root *cobra.Command, args []string) (outputFormat, error) {
	args = beforeSeparator(root, args)
	var refusal error
	var value string
	for i, word := range args {
		if refusal == nil && strings.HasPrefix(word, "-test.") {
			owner, _, _ := root.Find(args[:i])
			name, _, _ := strings.Cut(word, "=")
			refusal = newUsageError(owner, "unknown option %q", name)
		}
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
		return formatJSON, refusal
	}
	return formatText, refusal
}

// beforeSeparator keeps every argument before the first standalone --.
// Only separator detection needs to distinguish option values, because
// --backend can consume -- as its value. A -test. word anywhere in the
// returned slice is still rejected, including a separate option value.
func beforeSeparator(root *cobra.Command, args []string) []string {
	if !slices.Contains(args, "--") {
		return args
	}
	cmd, _, _ := root.Find(args)
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			return args[:i]
		}
		if cmd != nil && takesSeparateValue(cmd, args[i]) {
			i++
		}
	}
	return args
}

// takesSeparateValue reports whether the next word belongs to this option.
// The CLI's only short option is -h, which takes no value.
func takesSeparateValue(cmd *cobra.Command, word string) bool {
	name, long := strings.CutPrefix(word, "--")
	if !long || strings.Contains(name, "=") {
		return false
	}
	flag := cmd.Flag(name)
	return flag != nil && flag.NoOptDefVal == ""
}
