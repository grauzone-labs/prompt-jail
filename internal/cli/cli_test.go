package cli

import (
	"bytes"
	"fmt"

	"github.com/spf13/cobra"
)

// The program has no command yet that changes something, and "backend" is
// its only command with commands of its own, apart from prompt-jail itself,
// so the tests in test/e2e cannot show all that the rules of this package do
// to such commands. The tests in this package add made-up commands to the
// real command tree, above all "act", "box", "group", "make" and "drop". A
// real command of the same name would be found first, and these tests would
// run it; execute refuses that. Rename the made-up one then.

// execution is what one run of a command line on a command tree produced.
type execution struct {
	stdout   string
	stderr   string
	exitCode int
}

// execute runs args on the real command tree with the made-up commands added.
// Build the made-up commands anew for every call: cobra keeps the context and
// the options of a run on the command. A made-up command that has the name
// of a real one stops the test, before the real command can run.
func execute(args []string, commands ...*cobra.Command) execution {
	return executeOn(newRootCommand(), args, commands...)
}

// executeOn is execute for a test that needs the root command before the
// run, for example to reach the option every command accepts.
func executeOn(root *cobra.Command, args []string, commands ...*cobra.Command) execution {
	for _, madeUp := range commands {
		if isCommandOf(root, madeUp.Name()) {
			panic(fmt.Sprintf("the made-up command %q has the name of a real command, which this test would run; rename the made-up one", madeUp.Name()))
		}
	}
	root.AddCommand(commands...)
	var stdout, stderr bytes.Buffer
	exitCode := run(root, args, &stdout, &stderr)
	return execution{stdout: stdout.String(), stderr: stderr.String(), exitCode: exitCode}
}

// recordingCommand returns a command called "act" that records in ran
// whether it ran, and in dryRun whether it was a dry run.
func recordingCommand(ran, dryRun *bool) *cobra.Command {
	return &cobra.Command{
		Use:  "act [options]",
		Args: noArguments,
		RunE: func(cmd *cobra.Command, args []string) error {
			*ran = true
			var err error
			*dryRun, err = cmd.Flags().GetBool("dry-run")
			return err
		},
	}
}
