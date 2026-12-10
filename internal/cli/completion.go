package cli

import "github.com/spf13/cobra"

// refuseShellCompletion switches off both ways in which a cobra program
// serves shell completion. prompt-jail offers no shell completion, and a
// command that it does not list must not run anything.
func refuseShellCompletion(root *cobra.Command) {
	// The "completion" command, which writes completion scripts for shells.
	root.CompletionOptions.DisableDefaultCmd = true
	root.AddCommand(newCompletionRequestCommand())
}

// newCompletionRequestCommand answers __complete and __completeNoDesc as
// unknown commands. Under these two hidden names every cobra program
// otherwise answers a shell that asks how to complete a command line. cobra
// adds its own command of that name when a command line asks for it; this
// one is found first.
func newCompletionRequestCommand() *cobra.Command {
	return readOnly(&cobra.Command{
		Use:     cobra.ShellCompRequestCmd,
		Aliases: []string{cobra.ShellCompNoDescRequestCmd},
		Hidden:  true,
		// Take what follows the name as arguments, as cobra's command does.
		DisableFlagParsing: true,
		Args: func(cmd *cobra.Command, args []string) error {
			return unknownCommand(cmd.Parent(), cmd.CalledAs())
		},
		// Never reached: Args refuses first. cobra checks Args only for a
		// command that can run.
		RunE: func(cmd *cobra.Command, args []string) error { return nil },
	})
}
