package cli

import "github.com/spf13/cobra"

// commandGroup makes cmd a command that has commands of its own: a name that
// is not one of them is refused, with the commands the user may have meant.
// Run without a command, cmd shows its help; showing help changes nothing,
// so commandGroup declares cmd readOnly. A cmd that brings an action of its
// own, a RunE or a Run, is not declared: it says itself what a dry run means
// for it, like any other command. commandGroup sets the Args check of cmd: a
// command that has commands of its own takes no arguments.
func commandGroup(cmd *cobra.Command) *cobra.Command {
	cmd.Args = commandsOnly
	cmd.SuggestionsMinimumDistance = suggestionDistance
	if cmd.RunE == nil && cmd.Run == nil {
		cmd.RunE = showHelp
		readOnly(cmd)
	}
	return cmd
}

// commandsOnly is the Args check of a command that has commands of its own:
// what follows it must be one of them.
func commandsOnly(cmd *cobra.Command, args []string) error {
	if len(args) > 0 {
		return unknownCommand(cmd, args[0])
	}
	return nil
}

// showHelp is the RunE of a command that has commands of its own and is run
// without one.
func showHelp(cmd *cobra.Command, args []string) error {
	return cmd.Help()
}

// suggestionDistance is how many edits a typed name may be away from the
// name of a command for unknownCommand to suggest that command. A name that
// is the beginning of a command's name is suggested too. cobra never
// suggests the help command; the second line of the error names the help
// instead.
const suggestionDistance = 2
