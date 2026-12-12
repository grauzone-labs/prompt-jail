package cli

import (
	"io"

	"github.com/spf13/cobra"

	"github.com/grauzone-labs/prompt-jail/internal/sandbox"
)

func newRootCommand() *cobra.Command {
	registry := prerequisiteRegistry{backends: knownBackends(), shared: sharedPrerequisites()}
	return newRootCommandWithDependencies(registry, setupCanPrompt, sandbox.StateDir)
}

// newRootCommandWithDependencies registers all commands with the prerequisite
// checks, setup prompt policy and sandbox dependencies supplied by the caller.
func newRootCommandWithDependencies(registry prerequisiteRegistry, canPrompt func(io.Reader, io.Writer) bool, stateDir func() (string, error)) *cobra.Command {
	options := &globalOptions{output: formatText}
	var showVersion bool
	// Run without a command, prompt-jail shows the version or the help: it
	// only reads.
	root := readOnly(commandGroup(&cobra.Command{
		Use:   "prompt-jail [command] [options]",
		Short: "Create and manage sandboxes for AI coding agents",
		Long: `prompt-jail creates and manages sandboxes for AI coding agents. A sandbox
isolates an agent: the agent sees only the files, network addresses and
secrets you opened for it. Everything else is closed by default.

This build can list recorded sandboxes and preview lifecycle commands.
Creating, starting, stopping and deleting sandboxes requires an adapter,
the code that connects prompt-jail to the software that runs sandboxes.
Adapters are planned for future versions.

pjail is a short alias for prompt-jail: every command works under both names.

Every command accepts --dry-run and --output json. With --dry-run, a command
shows what it would do and changes nothing; a command that only reads, such
as version, prints the same with and without it.

For commands that change something, see the command's help for what its
dry run reports.

With --output json, a command prints its result as JSON for scripts.
Help is always plain text. Errors and diagnostic reports on failure
appear as plain text on stderr and leave stdout empty.

Exit codes:
  0  the command succeeded
  1  the command failed
  2  the command line was not understood, and nothing ran`,
		Example: `  # Show the version of this build
  prompt-jail version

  # The same through the short alias, as JSON for scripts
  pjail version --output json

  # Preview creating a sandbox
  prompt-jail create demo --backend podman --dry-run

  # Show the help of one command, with examples
  prompt-jail help version`,
		// cobra would print an error and the whole usage itself; printError
		// prints the error once, with the help that applies.
		SilenceErrors: true,
		SilenceUsage:  true,
		// Read the options of each command where they stand. Without this,
		// cobra guesses that an option it does not know yet takes a value and
		// skips a word, so that "--force create delete" would run delete.
		// Before the name of a command, only the options every command
		// accepts may stand; checkOrder refuses what else cobra reads there.
		TraverseChildren: true,
		// cobra runs this before the action of every command, the root
		// command included.
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			if err := checkOrder(cmd); err != nil {
				return err
			}
			return options.checkDryRun(cmd)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if showVersion {
				return printVersion(cmd, options)
			}
			return showHelp(cmd, args)
		},
	}))
	refuseShellCompletion(root)
	root.SetFlagErrorFunc(optionError)
	root.SetUsageTemplate(usageTemplate)

	// Persistent flags are inherited by every command; the others belong to
	// the root command alone. A name in backquotes is the word the help shows
	// for the option's value.
	dryRun := root.PersistentFlags().VarPF(dryRunOption{options}, "dry-run", "", "Show what the command would do without changing anything")
	dryRun.NoOptDefVal = "true" // what --dry-run without a value means
	root.PersistentFlags().Var(&options.output, "output", "Print the result as `format`: text or json")
	// Defined here, before cobra adds its own, to give the option this description.
	root.PersistentFlags().BoolP("help", "h", false, "Show help for the command")
	root.Flags().BoolVar(&showVersion, "version", false, "Show the version of prompt-jail")

	root.AddCommand(newVersionCommand(options))
	for _, registered := range registry.backends {
		registry.adapters.Register(registered.Declaration, registered.Adapter)
	}
	sandboxes := sandboxCommands{stateDir: stateDir, adapters: registry.adapters}
	root.AddCommand(newBackendCommand(options, registry))
	root.AddCommand(newDoctorCommand(options, registry))
	root.AddCommand(newSetupCommand(options, registry, canPrompt))
	root.AddCommand(newDefinitionCommand(options))
	root.AddCommand(newAgentCommand(options))
	root.AddCommand(newModuleCommand(options))
	root.AddCommand(sandboxes.newCreateCommand(options, registry.backends))
	root.AddCommand(sandboxes.newStartCommand(options))
	root.AddCommand(sandboxes.newStopCommand(options))
	root.AddCommand(sandboxes.newDeleteCommand(options))
	root.AddCommand(sandboxes.newListCommand(options))
	root.SetHelpCommand(newHelpCommand())
	return root
}
