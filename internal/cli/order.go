package cli

import (
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// checkOrder runs before the action of every command. cobra reads the words
// that stand before the name of a command with the options of the command
// above it, and what it read there is lost unless the command it then runs
// has the same option. checkOrder refuses a command line on which something
// was lost, so that a word the user typed never goes unnoticed:
//
//   - a "--" before the name of the command. It ends the options, and after
//     it nothing is read as a command. But cobra takes a "--" in that place
//     for an option with a value: it skips one word and reads the next one
//     as a command, so that "-- x delete box" would run delete.
//   - an option that only the command above has, as in "--version help".
//   - a word starting with "-test." before the end of the options, which
//     pflag would skip.
//
// With --help, cobra shows the help of the command it found, and does so
// before this check runs; showing help changes nothing.
func checkOrder(cmd *cobra.Command) error {
	// pflag silently ignores words starting with "-test.". Reject them
	// before an action, except among arguments following the real --.
	if words, ok := typedOptionWords(cmd.Root().Context(), cmd); ok {
		for _, word := range words {
			if strings.HasPrefix(word, "-test.") {
				return newUsageError(cmd, "unknown option %q", word)
			}
		}
	}
	for below, above := cmd, cmd.Parent(); above != nil; below, above = above, above.Parent() {
		// What above read of the words that stand before the name of below.
		read := above.Flags()
		if read.NArg() > 0 {
			// A word that is not an option. above gets one only on a command
			// line with a "--" before the name of below.
			return newUsageError(above, `"--" cannot stand before the command %q`, below.Name())
		}
		var lost *pflag.Flag
		read.Visit(func(option *pflag.Flag) {
			// An option that every command accepts is the same on cmd.
			if lost == nil && cmd.Flags().Lookup(option.Name) != option {
				lost = option
			}
		})
		if lost != nil {
			return newUsageError(above, "option --%s cannot stand before the command %q", lost.Name, below.Name())
		}
	}
	return nil
}
