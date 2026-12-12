// Package cli is the prompt-jail command-line interface: the commands of the
// prompt-jail program and the rules that every command follows.
//
// prompt-jail is one program. pjail is an alias for it, a symbolic link to
// the program, and the program behaves the same under both names: nothing
// in this package looks at the name it was started by.
//
// The package builds on the cobra library, which parses the command line and
// lays out the help. Where cobra's behaviour is switched off or replaced, a
// comment says why.
//
// # Rules every command follows
//
//   - It accepts the options in globalOptions: --dry-run and --output.
//   - It reports success by handing a result to globalOptions.print, which
//     writes it as text or as JSON. A command writes nothing else to stdout;
//     the one exception is help, which cobra lays out.
//   - A command that succeeds with a warning uses printWarning on stderr.
//     Its result still goes to stdout in the requested format.
//   - When it shows a plan for changes it will apply, the plan goes to
//     stderr. If it asks for confirmation, the prompt goes to stderr too.
//   - If a failed inspection or repair produced a report, the command uses
//     printFailedReport to show its findings as text on stderr and return
//     the error.
//   - It reports a problem by returning an error. The message says what went
//     wrong and, where a command fixes the problem, names that command. A
//     usageError means the command line was not understood: it gives exit
//     code 2, and printError names the help that applies. Any other error
//     means the command failed and gives exit code 1. If the error itself
//     has several details, such as problems with a definition, return a
//     detailedError. printError writes the details below its summary.
//   - Results and error messages are escaped through terminal.Text,
//     terminal.Line and harmlessJSON so control characters cannot alter
//     what the terminal displays. terminal.Text keeps line breaks.
//     The text method of a result escapes values it gets from elsewhere
//     with terminal.Line before it puts them on a line.
//     The fields of the result keep the value as it is, for the JSON form.
//     Use snake_case for new JSON keys with more than one word. Keep the
//     existing "freeForm" and "freeFormSteps" keys in definition previews.
//
// # Adding a command
//
//  1. Write a constructor like newVersionCommand. It takes the shared
//     *globalOptions and sets Use, Short, Long and Example. Use names a
//     required argument in angle brackets, such as "<sandbox>", and ends in
//     "[options]"; for a command that passes arguments on to another
//     program, "[options]" stands directly before the "--". Example holds
//     at least one command line, on a line of its own that starts with two
//     spaces and then prompt-jail or pjail. Tests check the "[options]" and
//     the example in the help of every command.
//     The command defines options of its own with cmd.Flags(). On a
//     command line they stand after the command's name; before it, only the
//     options every command accepts may stand, and any other is refused.
//     None of the command's own options takes the name of an option every
//     command accepts (dry-run, output, help): it would replace that
//     option, and a test fails for it. None takes the letter -h either:
//     cobra then panics on every command line that names the command, and
//     in that test.
//  2. Refuse a wrong command line with newUsageError, for example through
//     noArguments; a command without an Args check accepts any arguments.
//     cobra's own checks, such as cobra.ExactArgs and MarkFlagRequired,
//     return plain errors, which would give exit code 1.
//     An Args check only reads and decides: it changes nothing. The same
//     holds for the Set method of an option value of the command's own and
//     for the function of an option (cmd.Flags().Var and .Func): they keep
//     the value they are given and change nothing else. cobra runs all of
//     them before the dry-run check of step 4, so they also run in a dry
//     run, and they have run when a command line is refused as one on which
//     nothing ran. A command that changes something does all its work in
//     RunE. Pre-run and post-run hooks are forbidden on it and its
//     ancestors, except for the root hook that checks the command line.
//     If an option's value cannot start with a dash, reject option-shaped
//     values in Args before checking positional arguments, as create does
//     for --backend.
//  3. In RunE, return what options.print(cmd.OutOrStdout(), r) returns,
//     where r is the command's result, a type like versionResult.
//     cmd.OutOrStdout() is the stdout that Main was given, not os.Stdout, so
//     that run can notice a failed write and tests can read the output.
//  4. Say what --dry-run means for the command, with one of two declarations.
//     readOnly: the command changes nothing, so it does the same with and
//     without the option. showsDryRun: the command changes something, reads
//     options.dryRun itself and, in a dry run, shows what it would do and
//     changes nothing; it reports that as a result, like any other outcome.
//     A sandbox lifecycle preview starts with "Dry run:" in text. Its
//     JSON result includes "action" and "dry_run", true for a preview
//     and false for a completed action. If the preview finds a blocker,
//     explain it in text and in "block_reason" in JSON. Setup describes
//     its prerequisite plan and exit codes in its own help.
//     A command with neither declaration is refused under --dry-run, so that
//     the action of a command which forgot about the option never runs in a
//     dry run, and a test fails for it.
//     checkDryRun, which runs before the action of every command, has more
//     refusals for a command that changes something; its doc comment lists
//     them. It refuses a command line on which the user typed, before the
//     "--" that ends the options, a --dry-run word that cobra did not read
//     as the option, but as an argument or as the value of another option.
//     And it refuses every run of a command that is set up so that --dry-run
//     might not reach the shared option, or might reach it unseen;
//     hidesDryRun, passesOverOptions and renamesDryRun list the ways. So
//     never set DisableFlagParsing, FParseErrWhitelist or the settings of
//     the same kind in pflag, the library that reads the options for cobra,
//     on such a command or on a command above it: with the first, cobra
//     reads no options on the command's line; with the others, it passes
//     over options it does not know, a mistyped --dry-run included. And
//     never give the option --dry-run a second name or a short letter.
//     checkDryRun also refuses every run of a command whose constructor
//     called SetContext: run keeps the command line as typed in the context
//     that cobra hands to a command which has none, and the check needs it.
//     A command that needs a context of its own derives it from
//     cmd.Context() in its RunE. A test fails for a command that is set up
//     in one of these ways.
//     A command that passes arguments on, such as a later "exec", takes them
//     after "--" and reads its own options anywhere before the "--", as its
//     usage line says. Do not make it stop reading options at its first
//     argument (SetInterspersed): options behind that argument would become
//     arguments, which the usage line cannot show. After the "--", --dry-run
//     belongs to the command that is passed on.
//  5. Add the command in newRootCommandWithDependencies. A command that
//     has commands of its own is made with commandGroup, as the root
//     command is. Without commandGroup, cobra answers a mistyped command
//     name with the help and exit code 0.
//     Its constructor adds its commands with AddCommand. It defines no
//     options for its commands to inherit: the help lists inherited options
//     as "Options for every command", which only those of the root command
//     are; a test fails for it. If it brings an action of its own, step 4
//     applies to it as well.
//  6. Test the command in test/e2e through promptJail, the way a user runs
//     it. A command that changes something needs a test of its own dry run:
//     the tests over every command cannot show that it obeys --dry-run.
package cli

import (
	"context"
	"errors"
	"io"

	"github.com/spf13/cobra"

	"github.com/grauzone-labs/prompt-jail/internal/commandline"
)

// Main runs the command line given in args, without the program name, and
// returns the process exit code.
func Main(args []string, stdout, stderr io.Writer) int {
	return run(newRootCommand(), args, stdout, stderr)
}

// run executes args from root. It requires an unused command tree because
// cobra and pflag keep parsed options, the context and the position of -- on it.
func run(root *cobra.Command, args []string, stdout, stderr io.Writer) (code int) {
	defer func() {
		// A Go program that panics ends with exit code 2, which here means a
		// command line that was not understood. A panic is a failure.
		if cause := recover(); cause != nil {
			commandline.ReportPanic(stderr, "prompt-jail", cause, "")
			code = commandline.ExitFailure
		}
	}()
	if ctx := root.Context(); ctx != nil && ctx.Value(typedWordsKey{}) != nil {
		err := errors.New("the command tree was already used; create a fresh one")
		printError(stderr, err)
		return exitCode(err)
	}
	if args == nil {
		// With nil, cobra would read the enclosing process's arguments.
		args = []string{}
	}
	out := &writeFailures{to: stdout}
	root.SetContext(withTypedWords(context.Background(), args))
	root.SetArgs(args)
	root.SetOut(out)
	root.SetErr(stderr)
	err := root.Execute()
	if err == nil {
		// cobra drops the error when it cannot write the help.
		err = out.first
	}
	err = rootOptionError(root, err)
	printError(stderr, err)
	return exitCode(err)
}

// writeFailures passes writes on and remembers the first one that failed, so
// that a command whose output could not be written fails.
type writeFailures struct {
	to    io.Writer
	first error
}

func (w *writeFailures) Write(p []byte) (int, error) {
	n, err := w.to.Write(p)
	if err != nil && w.first == nil {
		w.first = err
	}
	return n, err
}
