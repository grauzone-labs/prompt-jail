package cli

import "github.com/spf13/cobra"

func newRootCommand() *cobra.Command {
	return newRootCommandWithPrerequisites(prerequisiteRegistry{backends: knownBackends(), shared: sharedPrerequisites()}, prepareSetupPrompt)
}

// newRootCommandWithPrerequisites wires backend and workstation checks into
// the commands, with a way to tell whether setup can prompt on its streams.
func newRootCommandWithPrerequisites(registry prerequisiteRegistry, preparePrompt promptPreparation) *cobra.Command {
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

This is an early version. It has only the commands listed below and cannot
create a sandbox yet.

pjail is a short alias for prompt-jail: every command works under both names.

Every command accepts --dry-run and --output json. With --dry-run, a command
shows what it would do and changes nothing; a command that only reads, such
as version, prints the same with and without it. Help is always plain text.
By default, output is plain text. In this mode, errors and any failure
report go to stderr.

With --output json, stdout contains one JSON object and stderr stays empty.
A failure adds "error" beside any report fields. It contains a stable "code",
a "message" and "details" (one string per detail line, or an empty array).
Success has no "error" field.

JSON error codes:` + errorCodesHelp() + `

JSON mode never prompts, so it cannot return "cancelled" today.

Ctrl-C, Ctrl-Break on Windows or SIGTERM stops the command. In JSON mode
the error code is "interrupted". A second signal forces immediate exit
and can leave output empty or incomplete. In text mode, a forced exit
prints one final line on stderr.
` + forcedExitStatus + `

Exit codes:
    0  the command succeeded
    1  the command failed
    2  the command line was not understood, and nothing ran
  130  interrupted by Ctrl-C (SIGINT) or Ctrl-Break on Windows
  143  interrupted by SIGTERM`,
		Example: `  # Show the version of this build
  prompt-jail version

  # The same through the short alias, as JSON for scripts
  pjail version --output json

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
			if state := interruptStateFrom(cmd.Root().Context()); state != nil {
				state.recordParsedOutput(cmd, nil)
			}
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
	root.PersistentFlags().Var(&options.output, outputOption, "Print the result as `format`: text or json")
	// Defined here, before cobra adds its own, to give the option this description.
	root.PersistentFlags().BoolP("help", "h", false, "Show help for the command")
	root.Flags().BoolVar(&showVersion, "version", false, "Show the version of prompt-jail")

	root.AddCommand(newVersionCommand(options))
	root.AddCommand(newBackendCommand(options, registry))
	root.AddCommand(newDoctorCommand(options, registry))
	root.AddCommand(newSetupCommand(options, registry, preparePrompt))
	root.AddCommand(newDefinitionCommand(options))
	root.AddCommand(newAgentCommand(options))
	root.AddCommand(newModuleCommand(options))
	root.SetHelpCommand(newHelpCommand())
	return root
}
