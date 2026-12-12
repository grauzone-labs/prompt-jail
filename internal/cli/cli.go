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
//   - In text mode, use printWarning on stderr for warnings that accompany
//     a successful result. JSON results carry warnings in their own fields.
//   - In text mode, plans for changes and confirmation prompts go to
//     stderr. In JSON mode, never prompt or write to stderr.
//   - Return a failedReport to keep an inspection or repair report with
//     its error. Text reports go to stderr. JSON reports share one object
//     with the error on stdout (JSON output ADR 0024). Implement
//     reportWithGuidance to add references or next steps to the message.
//   - Return newUsageError for a command line that was not understood
//     (exit 2). For other failures use withCode or a detailedError with
//     a code documented in the root help (exit 1). Uncoded errors such as
//     output failures map to internal. Only the outermost detailedError
//     supplies details. Keep format choices in describeFailure.
//     Explain what went wrong and name a command that can fix it when
//     one is available.
//   - Honor cancellation of cmd.Context(). An interrupt exits with 130
//     or 143 and supersedes the command's result (ADR 0025). A command
//     that makes changes registers its report before the first change
//     with interruptStateFrom(ctx).trackChanges. Use the same command
//     context for registration and applying fixes. trackChanges fails
//     outside run or when called twice.
//   - Results and error messages are escaped through terminal.Text,
//     terminal.Line and harmlessJSON so control characters cannot alter
//     what the terminal displays. terminal.Text keeps line breaks.
//     The text method of a result escapes values it gets from elsewhere
//     with terminal.Line before it puts them on a line.
//     The fields of the result keep the value as it is, for the JSON form.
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
//     nothing ran.
//  3. In RunE, return what options.print(cmd.OutOrStdout(), r) returns,
//     where r is the command's result, a type like versionResult.
//     Use cmd.OutOrStdout() so run can discard an interrupted result,
//     detect a failed write and let tests read the output.
//  4. Say what --dry-run means for the command, with one of two declarations.
//     readOnly: the command changes nothing, so it does the same with and
//     without the option. showsDryRun: the command changes something, reads
//     options.dryRun itself and, in a dry run, shows what it would do and
//     changes nothing; it reports that as a result, like any other outcome.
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
//  5. Add the command in newRootCommandWithPrerequisites. A command that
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
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/grauzone-labs/prompt-jail/internal/commandline"
)

// Main runs the command line given in args, without the program name, and
// returns the process exit code. A second interrupt exits the process
// immediately, without returning from Main. The caller must exit with the
// returned status because a cancelled read can remain blocked until exit.
func Main(args []string, stdout, stderr io.Writer) int {
	return run(newRootCommand(), args, stdout, stderr)
}

// run executes the command line in args on the command tree below root.
func run(root *cobra.Command, args []string, stdout, stderr io.Writer) (code int) {
	var state interruptState
	defer func() {
		// A Go program that panics ends with exit code 2, which here means a
		// command line that was not understood. A panic is a failure.
		if cause := recover(); cause != nil {
			if state.output.json.Load() {
				// A panic can contain input data. Give scripts reporting guidance
				// without copying the panic payload into their logs.
				publishJSONFailure(stdout, &detailedError{
					summary: "internal error. " + commandline.BugReport,
					details: []string{"Include the output of prompt-jail version and steps to reproduce the problem. Omit sensitive information."},
				})
			} else {
				commandline.ReportPanic(stderr, "prompt-jail", cause, "")
			}
			code = commandline.ExitFailure
		}
	}()
	format, refusal := scanEarlyOptions(root, args)
	state.recordOutput(format)
	ctx, stop := state.output.listen(stderr)
	defer stop()
	// Commit one result only after the command has returned. An interrupt
	// during a check must replace its result, never append a second document.
	var out bytes.Buffer
	ctx = context.WithValue(ctx, interruptStateKey{}, &state)
	root.SetContext(withTypedWords(ctx, args))
	root.SetArgs(args)
	root.SetOut(&out)
	root.SetErr(stderr)
	err := executeCommand(root, refusal, &state)
	return publishResult(stdout, stderr, &out, state.output.json.Load(), err)
}

// executeCommand runs the selected command and resolves cancellation before publication.
func executeCommand(root *cobra.Command, refusal error, state *interruptState) (err error) {
	defer state.resolveInterrupt(root.Context(), &err)

	if refusal != nil {
		return refusal
	}
	cmd, runErr := root.ExecuteC()
	err = rootOptionError(root, runErr)
	state.recordParsedOutput(cmd, err)
	return err
}

// publishResult delivers the buffered output or its replacement failure.
// A partial document cannot be followed by another one on the same stream.
func publishResult(stdout, stderr io.Writer, out *bytes.Buffer, jsonOutput bool, err error) int {
	if err == nil {
		var n int64
		n, err = out.WriteTo(stdout)
		if err == nil {
			return commandline.ExitOK
		}
		if n > 0 && jsonOutput {
			return commandline.ExitFailure
		}
	}
	if jsonOutput {
		return publishJSONFailure(stdout, err)
	}
	var interrupted *interruption
	if errors.As(err, &interrupted) && interrupted.status == commandline.ExitInterrupt {
		finishInterruptLine(stderr)
	}
	var failed *failedReport
	if errors.As(err, &failed) {
		if writeErr := printReport(stderr, failed.report); writeErr != nil {
			err = fmt.Errorf("%w. Could not write the report: %w", err, writeErr)
		}
	}
	return printError(stderr, err)
}
