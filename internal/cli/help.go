package cli

import (
	"strings"

	"github.com/spf13/cobra"
)

const usageAndSignalExits = `    2  the command line was not understood, and nothing ran
  130  interrupted by Ctrl-C (SIGINT) or Ctrl-Break on Windows
  143  interrupted by SIGTERM`

const firstSignalExit = "The first signal determines the exit code."

const forcedExitHelp = `A second signal, such as another Ctrl-C, forces immediate exit. Output may
be empty or incomplete. ` + firstSignalExit + `
In text mode, a forced exit prints one final line on stderr.`

func helpCommand(command string) string { return command + " --help" }

// setHelpReference keeps command-specific reference text, including
// backend descriptions, out of the template source. A child
// inherits the layout from its parent but uses its own annotations.
func setHelpReference(cmd *cobra.Command, reference string) {
	if cmd.Annotations == nil {
		cmd.Annotations = make(map[string]string)
	}
	cmd.Annotations["helpReference"] = strings.TrimSpace(reference)
	cmd.SetUsageTemplate(usageTemplate)
}

// usageTemplate lays out the part of a command's help below its description,
// in place of cobra's own layout. It lists the options every command accepts
// in a section of their own, below the command's own options. It is written
// in the syntax of Go's text/template package; rpad and
// trimTrailingWhitespaces are functions that cobra adds.
//
// Two places need cobra knowledge. cobra does not count the help command as
// an "available" command, so the Commands section names it explicitly. And
// the options every command accepts are defined on the root command and
// inherited by the others, so the root command finds them among its own
// (PersistentFlags) and every other command among the inherited ones.
const usageTemplate = `Usage:
  {{if .HasParent}}{{.Parent.CommandPath}} {{end}}{{.Use}}{{if .HasExample}}

Examples:
{{.Example}}{{end}}{{if .HasAvailableSubCommands}}

Commands:{{range .Commands}}{{if or .IsAvailableCommand (eq .Name "help")}}
  {{rpad .Name .NamePadding}} {{.Short}}{{end}}{{end}}{{end}}{{$own := .LocalFlags}}{{$shared := .InheritedFlags}}{{if not .HasParent}}{{$own = .LocalNonPersistentFlags}}{{$shared = .PersistentFlags}}{{end}}{{if $own.HasAvailableFlags}}

Options:
{{$own.FlagUsages | trimTrailingWhitespaces}}{{end}}{{if $shared.HasAvailableFlags}}

Options for every command:
{{$shared.FlagUsages | trimTrailingWhitespaces}}{{end}}{{if .HasAvailableSubCommands}}

Run "{{.CommandPath}} [command] --help" for the help of one command.{{end}}{{with .Annotations.helpReference}}

{{.}}{{end}}
`

// newHelpCommand replaces cobra's help command, which answers an unknown
// command name on stdout with exit code 0 and has no examples.
func newHelpCommand() *cobra.Command {
	return readOnly(&cobra.Command{
		Use:   "help [command] [options]",
		Short: "Show help for prompt-jail or for one command",
		Long: `Show what prompt-jail or one of its commands does, with examples and options.

"prompt-jail [command] --help" shows the same.`,
		Example: `  # Show the help of prompt-jail
  prompt-jail help

  # Show the help of the version command
  prompt-jail help version`,
		RunE: func(cmd *cobra.Command, args []string) error {
			// Find walks down the command names in args and returns the
			// command it reached and the arguments it could not follow.
			topic, rest, err := cmd.Root().Find(args)
			if err != nil {
				return err
			}
			if topic.Hidden {
				// A command the help does not list, such as the names shells
				// call for completion, is unknown to the user.
				return unknownCommand(topic.Parent(), typedName(topic, args))
			}
			if len(rest) > 0 {
				return unknownCommand(topic, rest[0])
			}
			return topic.Help()
		},
	})
}

// typedName returns the name under which args call cmd: its name or another
// name it answers to (cobra's Aliases).
func typedName(cmd *cobra.Command, args []string) string {
	for _, arg := range args {
		if arg == cmd.Name() || cmd.HasAlias(arg) {
			return arg
		}
	}
	return cmd.Name()
}
