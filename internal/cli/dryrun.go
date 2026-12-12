package cli

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// The two declarations of what --dry-run means for a command. cobra keeps
// them as annotations of the command.
const (
	readOnlyAnnotation    = "prompt-jail/read-only"
	showsDryRunAnnotation = "prompt-jail/shows-dry-run"
)

// readOnly declares that cmd changes nothing. Such a command does the same
// with and without --dry-run.
func readOnly(cmd *cobra.Command) *cobra.Command {
	return declare(cmd, readOnlyAnnotation)
}

// showsDryRun declares that cmd changes something and reads the dryRun
// option itself: in a dry run it shows what it would do and changes nothing.
func showsDryRun(cmd *cobra.Command) *cobra.Command {
	return declare(cmd, showsDryRunAnnotation)
}

func declare(cmd *cobra.Command, annotation string) *cobra.Command {
	if cmd.Annotations == nil {
		cmd.Annotations = map[string]string{}
	}
	cmd.Annotations[annotation] = "declared"
	return cmd
}

func declared(cmd *cobra.Command, annotation string) bool {
	_, ok := cmd.Annotations[annotation]
	return ok
}

// checkDryRun runs before the action of every command. It keeps the promise
// of --dry-run that nothing changes, also for a command that never looks at
// the option. For a command that is not readOnly, it refuses:
//
//   - a dry run, when the command did not declare showsDryRun;
//   - every run, when the command, or a command above it, is set up so that
//     --dry-run on its command line might not reach the shared option, or
//     might reach it unseen; see hidesDryRun;
//   - a command line on which the user typed, before the "--" that ends the
//     options, a --dry-run word that cobra did not read as the option; see
//     dryRunWordsTyped, also for the floor, a last check under that
//     rule. That check needs the words of the command line as typed, which
//     run keeps in the context of the commands; a command that lost them
//     is refused as well. So is a command line on which the option was set
//     more often than the user typed it, which no command that follows the
//     package comment brings about: it would take a command that sets the
//     option itself.
//
// cobra has by then checked the arguments of the command and read its
// options: an Args check, and the Set method or the function of an option,
// run before this check. They must change nothing; step 2 of the package
// comment says so.
func (o *globalOptions) checkDryRun(cmd *cobra.Command) error {
	if declared(cmd, readOnlyAnnotation) {
		return nil
	}
	words, known := typedOptionWords(cmd.Context(), cmd)
	typedDryRun, lastAsks := dryRunWordsTyped(cmd, words)
	switch {
	case hidesDryRun(cmd):
		return fmt.Errorf("%q, or a command above it, is set up so that a --dry-run on its command line could go unnoticed; it was not run", cmd.CommandPath())
	case !known:
		return fmt.Errorf("%q does not have the command line it was called with, so prompt-jail cannot tell whether --dry-run was given; it was not run", cmd.CommandPath())
	case typedDryRun > o.dryRunWordsRead:
		return newUsageError(cmd, "a --dry-run on the command line was read as an argument or as the value of an option, not as the option; nothing ran")
	case typedDryRun < o.dryRunWordsRead:
		return fmt.Errorf("%q read --dry-run more often than it stands on the command line, so prompt-jail cannot tell what was asked; it was not run", cmd.CommandPath())
	case lastAsks && !o.dryRun:
		// As many words read as typed, and still the option does not say
		// what one of the two last words asks. A word was not read and
		// something that was not typed set the option in its place; or
		// something switched the option off after cobra read it; or, on a
		// command with a second spelling, a later word in that spelling
		// says false after a --dry-run in the option's own spelling.
		return newUsageError(cmd, "a --dry-run on the command line asks for a dry run, but the command would run for real; nothing ran")
	case o.dryRun && !declared(cmd, showsDryRunAnnotation):
		return fmt.Errorf("%q cannot yet show what it would do, so it was not run with --dry-run; nothing was changed", cmd.CommandPath())
	}
	return nil
}

// hidesDryRun reports whether --dry-run on the command line of cmd might not
// reach the dryRun option, or might reach it unseen. Either cmd defines an
// option called dry-run of its own, which takes the place of the shared one.
// Or cobra passes over words of the command line: see passesOverOptions. Or
// the shared option has a second name or a short letter; a word with the
// letter would set it without being counted as a --dry-run word: see
// renamesDryRun. The last two count for cmd and for every command above it,
// because cobra reads the words before the name of a command with the
// options of the command above.
func hidesDryRun(cmd *cobra.Command) bool {
	// On the root command, the shared option is its own.
	if cmd.HasParent() && cmd.LocalFlags().Lookup("dry-run") != nil {
		return true
	}
	shared := cmd.Root().PersistentFlags().Lookup("dry-run")
	for reader := cmd; reader != nil; reader = reader.Parent() {
		if passesOverOptions(reader) || renamesDryRun(reader, shared) {
			return true
		}
	}
	return false
}

// renamesDryRun reports whether the options that cmd defines give shared,
// the option --dry-run that every command accepts, a second name or a short
// letter: an option of another name that sets the same value, or a letter
// on any option that sets it. The letter is what the count cannot see:
// isDryRunWord knows a --dry-run word by its long name, so a word such as
// "-s=false" would set the option without being counted, and could make up
// for a --dry-run that was typed and not read. A second long name is
// counted, because isDryRunWord asks cobra what a long name stands for; it
// is refused all the same, so that --dry-run stays the one name of the
// option. renamesDryRun knows a second name by the kind of its value,
// dryRunOption; a value of another kind that sets the option is a command
// setting the option itself: renamesDryRun does not see it, and where it
// makes the two counts even, only the floor under the count holds; see
// dryRunWordsTyped.
func renamesDryRun(cmd *cobra.Command, shared *pflag.Flag) bool {
	renames := false
	cmd.LocalFlags().VisitAll(func(option *pflag.Flag) {
		if _, sets := option.Value.(dryRunOption); sets && (option != shared || option.Shorthand != "") {
			renames = true
		}
	})
	return renames
}

// passesOverOptions reports whether cobra reads the options of cmd without
// noticing every one: cmd reads its command line itself (cobra's
// DisableFlagParsing), or it ignores options it does not know, a mistyped
// --dry-run included. That setting has three names. cobra's is
// FParseErrWhitelist. pflag, the library that reads the options for cobra,
// has ParseErrorsAllowlist and the older ParseErrorsWhitelist on the options
// of the command, and obeys both; cobra overwrites the first with its own
// setting before it reads a command line and leaves the second alone. The
// first counts here all the same: the test that walks the command tree asks
// before any command line is read.
func passesOverOptions(cmd *cobra.Command) bool {
	pflagSettings := cmd.Flags()
	return cmd.DisableFlagParsing || cmd.FParseErrWhitelist.UnknownFlags ||
		pflagSettings.ParseErrorsAllowlist.UnknownFlags || pflagSettings.ParseErrorsWhitelist.UnknownFlags
}

// dryRunWordsTyped returns how many --dry-run words there are in words, the
// words of the command line of cmd as the user typed them up to the "--"
// that ends the options, and whether the last of them asks for a dry run;
// the second paragraph says which words it takes for the last. The rule
// that checkDryRun keeps with them: every such word must have been
// read as the option, or a command that is not readOnly does not run.
// dryRunWordsRead in globalOptions is how many were.
//
// The second result is a floor under that rule. When every word was read,
// the option says what the last word that counts asks. If that word asks
// for a dry run and the option is off, the command does not run, however
// the two counts came to be even. A command that sets the option itself
// can make them even; then only this floor holds. The floor looks a second
// time, at the last word that is spelled --dry-run, for which it asks
// cobra nothing. So no spelling or name that a command taught cobra lets a
// command line run for real on which the last word spelled --dry-run asks
// for a dry run. The second look also refuses a line on which every word
// was read: on a command with a second spelling,
// "--dry-run --dry_run=false".
//
// cobra reads such a word as something else when it stands where an
// argument or a value is due: as an argument, for a command that stops
// reading options at its first argument (pflag's SetInterspersed), or as
// the value of an option whose own value was missing, as in
// "--name --dry-run". What the word says makes no difference. A
// "--dry-run=false" that was taken as a value switches nothing off, and a
// --dry-run that was read does not make up for one that was not:
// "--name --dry-run --dry-run" is refused too.
//
// The check counts the words as the user typed them, so it does not depend
// on the kind of option that took a word. The words behind the "--" that
// ends the options do not count: there, --dry-run belongs to whatever the
// arguments are passed on to. optionWords finds that "--". An option can
// still be given the text on purpose, in one word: "--name=--dry-run".
func dryRunWordsTyped(cmd *cobra.Command, words []string) (typed int, lastAsks bool) {
	var lastCounted, lastSpelled bool
	for _, word := range words {
		if isDryRunWord(cmd, word) {
			typed++
			lastCounted = asksForDryRun(word)
		}
		if spelledDryRun(word) {
			lastSpelled = asksForDryRun(word)
		}
	}
	return typed, lastCounted || lastSpelled
}

// spelledDryRun reports whether word is the option --dry-run in its own
// spelling, with or without a value, or with the single dash of a slip.
func spelledDryRun(word string) bool {
	name, _, _ := strings.Cut(word, "=")
	return name == "--dry-run" || name == "-dry-run"
}

// asksForDryRun reports whether a --dry-run word asks for a dry run. Only
// a word with a value that means false does not: one without a value asks,
// and so does one with a value that is neither true nor false, because the
// user meant the option.
func asksForDryRun(word string) bool {
	_, value, _ := strings.Cut(word, "=")
	// A word without a value has the value "", which is neither.
	on, err := strconv.ParseBool(value)
	return on || err != nil
}

// optionWords returns the words of typed, the command line as the user typed
// it, up to the "--" that ends the options of cmd, or all of them when no
// "--" ends them. The first "--" on the line need not be that one: an
// option that needs a value takes a "--" as its value. On
// "--name -- --note --dry-run", no "--" ends the options, and --dry-run is
// the value of --note.
//
// cobra has read the command line by now. It keeps the words behind the
// "--" that ended the options as they were typed, at the end of the
// arguments of cmd, and tells how many arguments stood before it
// (ArgsLenAtDash), so the place of that "--" follows from the end of the
// line. When a command that stops reading options at its first argument
// (pflag's SetInterspersed) has stopped at one, cobra reports no "--"; the
// first "--" behind that argument then stands in for it: cobra hands it to
// the command as an argument, and the words behind it are passed on all
// the same. If the place worked out is not on the line, or the word there
// is not a "--", every word counts: checkDryRun then refuses a --dry-run
// rather than overlooks it.
func optionWords(cmd *cobra.Command, typed []string) []string {
	arguments := cmd.Flags().Args()
	argumentsBefore := cmd.Flags().ArgsLenAtDash() // -1 when no "--" ended the options
	firstDoubleDash := slices.Index(arguments, "--")
	// passedOn is how many words stand behind the "--".
	var passedOn int
	switch {
	case argumentsBefore >= 0:
		// cobra ended the options at a "--" and left it out of the
		// arguments, of which argumentsBefore stood before it.
		passedOn = len(arguments) - argumentsBefore
	case firstDoubleDash >= 0:
		// A command that stops reading options at its first argument gets
		// a "--" behind that argument as an argument; firstDoubleDash is
		// its place among the arguments.
		passedOn = len(arguments) - firstDoubleDash - 1
	default:
		return typed
	}
	end := len(typed) - passedOn - 1
	if end < 0 || end >= len(typed) || typed[end] != "--" {
		return typed
	}
	return typed[:end]
}

// isDryRunWord reports whether word is the option --dry-run as a user types
// it on the command line of cmd, with or without a value. It asks cobra
// which option the long name of the word stands for, for cmd and for every
// command above it, which read the words before the next command name. So
// a word counts in every spelling in which one of them reads it as the
// option, also in one that a command taught cobra with pflag's
// SetNormalizeFunc, which the package comment does not provide for.
// hidesDryRun refuses a command on which the option has a short letter, the
// one form this lookup does not see; it refuses a command on which the
// option has a second name as well. With the lookup and that refusal
// together, every word that cobra reads as the option is a word that is
// counted here, and none that was read can make up for one that was not.
//
// A single dash counts too: it is a likely slip, and cobra never reads that
// word as the option.
func isDryRunWord(cmd *cobra.Command, word string) bool {
	name, _, _ := strings.Cut(word, "=")
	if name == "-dry-run" {
		return true
	}
	name, long := strings.CutPrefix(name, "--")
	if !long || name == "" {
		return false
	}
	for reader := cmd; reader != nil; reader = reader.Parent() {
		if option := reader.Flags().Lookup(name); option != nil {
			if _, shared := option.Value.(dryRunOption); shared {
				return true
			}
		}
	}
	return false
}

// typedWordsKey is the key under which run keeps the words of the command
// line, as the user typed them, in the context of the commands. cobra hands
// that context only to a command that has none, so a constructor never calls
// SetContext: checkDryRun refuses a command that lacks these words. A
// command that needs a context of its own derives it from cmd.Context() in
// its RunE; in the constructor, cmd.Context() is still nil.
type typedWordsKey struct{}

// typedOptionWords reads the original line up to the option terminator.
func typedOptionWords(ctx context.Context, cmd *cobra.Command) ([]string, bool) {
	if ctx == nil {
		return nil, false
	}
	typed, known := ctx.Value(typedWordsKey{}).([]string)
	return optionWords(cmd, typed), known
}

func withTypedWords(ctx context.Context, words []string) context.Context {
	return context.WithValue(ctx, typedWordsKey{}, words)
}

func init() {
	// Run the root command's check before the action of every command, also
	// below a command that brings a check of its own. cobra otherwise runs
	// only the nearest one, which would let such a command skip checkDryRun.
	cobra.EnableTraverseRunHooks = true
}
