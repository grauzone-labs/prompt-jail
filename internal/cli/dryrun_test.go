package cli

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func TestDryRunNeverRunsACommandThatDeclaredNothing(t *testing.T) {
	var ran, dryRun bool

	got := execute([]string{"act", "--dry-run"}, recordingCommand(&ran, &dryRun))

	if ran {
		t.Error("the command ran in a dry run")
	}
	want := execution{
		stderr:   `prompt-jail: "prompt-jail act" cannot yet show what it would do, so it was not run with --dry-run; nothing was changed` + "\n",
		exitCode: 1,
	}
	if got != want {
		t.Errorf("act --dry-run = %+v, want %+v", got, want)
	}
}

func TestDryRunCheckCannotBeSkippedByACommandWithItsOwnCheck(t *testing.T) {
	var ran, dryRun bool
	group := commandGroup(&cobra.Command{
		Use: "group [command] [options]",
		// cobra runs only the nearest such check unless told otherwise.
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error { return nil },
	})
	group.AddCommand(recordingCommand(&ran, &dryRun))

	got := execute([]string{"group", "act", "--dry-run"}, group)

	if ran || got.exitCode != 1 {
		t.Errorf("ran = %v, %+v; want the command refused with exit code 1", ran, got)
	}
}

func TestCommandThatDeclaredNothingRunsWithoutDryRun(t *testing.T) {
	var ran, dryRun bool

	got := execute([]string{"act"}, recordingCommand(&ran, &dryRun))

	if !ran || got != (execution{}) {
		t.Errorf("ran = %v, %+v; want the command run with exit code 0", ran, got)
	}
}

func TestDryRunRunsACommandThatOnlyReads(t *testing.T) {
	var ran, dryRun bool

	got := execute([]string{"act", "--dry-run"}, readOnly(recordingCommand(&ran, &dryRun)))

	if !ran || got != (execution{}) {
		t.Errorf("ran = %v, %+v; want the command run with exit code 0", ran, got)
	}
}

func TestDryRunReachesACommandThatShowsWhatItWouldDo(t *testing.T) {
	var ran, dryRun bool

	got := execute([]string{"act", "--dry-run"}, showsDryRun(recordingCommand(&ran, &dryRun)))

	if !ran || !dryRun || got != (execution{}) {
		t.Errorf("ran = %v, dry run = %v, %+v; want the command run as a dry run with exit code 0", ran, dryRun, got)
	}
}

// settingsThatPassOverOptions make cobra read a command line without
// noticing an option it does not know, such as a mistyped --dryrun.
var settingsThatPassOverOptions = map[string]func(*cobra.Command){
	// cobra reads no options at all.
	"reads its command line itself": func(cmd *cobra.Command) {
		cmd.DisableFlagParsing = true
		cmd.Args = nil
	},
	// cobra ignores options it does not know.
	"ignores unknown options": func(cmd *cobra.Command) {
		cmd.FParseErrWhitelist.UnknownFlags = true
	},
	// The same setting under the name it had in pflag, the library that
	// reads the options for cobra. pflag still obeys it.
	"ignores unknown options, by pflag's older setting": func(cmd *cobra.Command) {
		cmd.Flags().ParseErrorsWhitelist.UnknownFlags = true
	},
}

// settingsThatHideDryRun are the settings of a command that can keep
// --dry-run on its command line from reaching the shared option.
var settingsThatHideDryRun = func() map[string]func(*cobra.Command) {
	settings := map[string]func(*cobra.Command){
		// The command's own option takes the place of the shared one.
		"has its own dry-run option": func(cmd *cobra.Command) {
			cmd.Flags().Bool("dry-run", false, "")
		},
	}
	maps.Copy(settings, settingsThatPassOverOptions)
	return settings
}()

func TestCommandOnWhoseLineDryRunCouldGoUnnoticedNeverRunsUnlessItOnlyReads(t *testing.T) {
	for name, setting := range settingsThatHideDryRun {
		for _, args := range [][]string{{"act", "--dry-run"}, {"--dry-run", "act"}, {"act", "--dryrun"}, {"act"}} {
			t.Run(name+": "+strings.Join(args, " "), func(t *testing.T) {
				var ran, dryRun bool
				command := showsDryRun(recordingCommand(&ran, &dryRun))
				setting(command)

				got := execute(args, command)

				// Refused by the check, or as a command line that was not
				// understood; never run.
				if ran || got.exitCode == 0 {
					t.Errorf("ran = %v, %+v; want the command refused", ran, got)
				}
			})
		}
		t.Run(name+": refused by the check", func(t *testing.T) {
			var ran, dryRun bool
			command := showsDryRun(recordingCommand(&ran, &dryRun))
			setting(command)

			got := execute([]string{"act"}, command)

			if ran || got.exitCode != 1 || !strings.Contains(got.stderr, "it was not run") {
				t.Errorf("ran = %v, %+v; want the command refused with exit code 1", ran, got)
			}
		})
	}
}

func TestSettingsThatHideDryRunAreNoObstacleForACommandThatOnlyReads(t *testing.T) {
	for name, setting := range settingsThatHideDryRun {
		t.Run(name, func(t *testing.T) {
			var ran, dryRun bool
			command := readOnly(recordingCommand(&ran, &dryRun))
			setting(command)

			got := execute([]string{"act"}, command)

			if !ran || got != (execution{}) {
				t.Errorf("ran = %v, %+v; want the command run with exit code 0", ran, got)
			}
		})
	}
}

// The walk over the command tree asks hidesDryRun before any command line
// is read. cobra's overwriting of pflag's present setting has not happened
// then, so that setting counts as well.
func TestEverySettingThatPassesOverOptionsIsSeenBeforeACommandLineIsRead(t *testing.T) {
	settings := maps.Clone(settingsThatPassOverOptions)
	settings["ignores unknown options, by pflag's present setting"] = func(cmd *cobra.Command) {
		cmd.Flags().ParseErrorsAllowlist.UnknownFlags = true
	}
	for name, setting := range settings {
		t.Run(name, func(t *testing.T) {
			var ran, dryRun bool
			command := recordingCommand(&ran, &dryRun)
			if hidesDryRun(command) {
				t.Fatal("hidesDryRun = true before the setting")
			}
			setting(command)

			if !hidesDryRun(command) {
				t.Error("hidesDryRun = false, want true")
			}
			below := recordingCommand(&ran, &dryRun)
			command.AddCommand(below)
			if !hidesDryRun(below) {
				t.Error("hidesDryRun = false for a command below it, want true")
			}
		})
	}
}

// groupAbove returns a made-up command "group" with command as its one
// command.
func groupAbove(command *cobra.Command) *cobra.Command {
	group := commandGroup(&cobra.Command{Use: "group [command] [options]"})
	group.AddCommand(command)
	return group
}

// cobra reads the words before the name of a command with the options of
// the command above it. A command above that passes over options loses a
// mistyped "--dryrun=true" there, and the command would run for real.
func TestCommandBelowACommandThatPassesOverOptionsNeverRunsUnlessItOnlyReads(t *testing.T) {
	for name, setting := range settingsThatPassOverOptions {
		for _, args := range [][]string{{"group", "act"}, {"group", "--dryrun=true", "act"}, {"group", "--dry-run", "act"}, {"group", "act", "--dry-run"}} {
			t.Run(name+": "+strings.Join(args, " "), func(t *testing.T) {
				var ran, dryRun bool
				group := groupAbove(showsDryRun(recordingCommand(&ran, &dryRun)))
				setting(group)
				group.Args = commandsOnly // one of the settings takes the Args check away

				got := execute(args, group)

				if ran || got.exitCode != 1 || !strings.Contains(got.stderr, "it was not run") {
					t.Errorf("ran = %v, %+v; want the command refused with exit code 1", ran, got)
				}
			})
		}
		t.Run(name+": a command that only reads", func(t *testing.T) {
			var ran, dryRun bool
			group := groupAbove(readOnly(recordingCommand(&ran, &dryRun)))
			setting(group)
			group.Args = commandsOnly // one of the settings takes the Args check away

			got := execute([]string{"group", "act"}, group)

			if !ran || got != (execution{}) {
				t.Errorf("ran = %v, %+v; want the command run with exit code 0", ran, got)
			}
		})
	}
}

// A command can also set pflag's present setting itself. cobra overwrites it
// before it reads the command line, so the setting does nothing.
func TestPflagSettingThatCobraOverwritesDoesNotPassOverOptions(t *testing.T) {
	var ran, dryRun bool
	command := showsDryRun(recordingCommand(&ran, &dryRun))
	command.Flags().ParseErrorsAllowlist.UnknownFlags = true

	got := execute([]string{"act", "--dryrun"}, command)

	want := execution{
		stderr:   `prompt-jail: unknown option "--dryrun"` + "\n" + `Run "prompt-jail act --help" for usage.` + "\n",
		exitCode: 2,
	}
	if ran || got != want {
		t.Errorf("ran = %v, %+v; want %+v", ran, got, want)
	}
}

// dryRunNotReadBy is how the command called path refuses a command line on
// which the user typed a --dry-run word that cobra did not read as the
// option.
func dryRunNotReadBy(path string) execution {
	return execution{
		stderr: "prompt-jail: a --dry-run on the command line was read as an argument or as the value of an option, not as the option; nothing ran\n" +
			`Run "` + path + ` --help" for usage.` + "\n",
		exitCode: 2,
	}
}

var dryRunNotRead = dryRunNotReadBy("prompt-jail act")

// noDryRun is how a command line is refused on which a --dry-run word asks
// for a dry run and the command would still run for real.
var noDryRun = execution{
	stderr: "prompt-jail: a --dry-run on the command line asks for a dry run, but the command would run for real; nothing ran\n" +
		`Run "prompt-jail act --help" for usage.` + "\n",
	exitCode: 2,
}

// A command that passes arguments on can be set up to stop reading options
// at its first argument, although the package comment says not to. A
// --dry-run after that argument is then an argument: the command would run
// for real although the user asked for a dry run.
func TestDryRunAmongTheArgumentsOfACommandNeverRunsIt(t *testing.T) {
	passesArgumentsOn := func(ran, dryRun *bool) *cobra.Command {
		command := showsDryRun(recordingCommand(ran, dryRun))
		command.Args = nil
		command.Flags().SetInterspersed(false)
		return command
	}
	for _, args := range [][]string{
		{"act", "box", "--dry-run"},
		{"act", "box", "--dry-run=true", "--", "ls"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var ran, dryRun bool

			got := execute(args, passesArgumentsOn(&ran, &dryRun))

			if ran || got != dryRunNotRead {
				t.Errorf("ran = %v, %+v; want %+v", ran, got, dryRunNotRead)
			}
		})
	}
	for _, tc := range []struct {
		args       []string
		wantDryRun bool
	}{
		{[]string{"act", "--dry-run", "box"}, true},
		// After "--" the option belongs to what the arguments are passed on to.
		{[]string{"act", "box", "--", "ls", "--dry-run"}, false},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			var ran, dryRun bool

			got := execute(tc.args, passesArgumentsOn(&ran, &dryRun))

			if !ran || dryRun != tc.wantDryRun || got != (execution{}) {
				t.Errorf("ran = %v, dry run = %v, %+v; want the command run, dry run = %v", ran, dryRun, got, tc.wantDryRun)
			}
		})
	}
}

// upperCase is an option value of a command's own that does not keep the
// word it was given.
type upperCase string

func (u *upperCase) String() string         { return string(*u) }
func (u *upperCase) Type() string           { return "text" }
func (u *upperCase) Set(value string) error { *u = upperCase(strings.ToUpper(value)); return nil }

// withOptionsOfEveryKind returns the recording command with options of the
// kinds that take a value: text, a list, pairs, an option that calls a
// function, and a value type of the command's own.
func withOptionsOfEveryKind(ran, dryRun *bool) *cobra.Command {
	command := showsDryRun(recordingCommand(ran, dryRun))
	command.Flags().StringP("name", "n", "", "")
	command.Flags().StringSlice("hosts", nil, "")
	command.Flags().StringToString("label", nil, "")
	command.Flags().Func("note", "", func(string) error { return nil })
	command.Flags().Var(new(upperCase), "mode", "")
	command.Flags().StringP("device", "d", "", "")
	return command
}

// cobra takes the word after an option that needs a value as that value,
// whatever the word. An empty shell variable is enough to lose the value:
// "act --name $NAME --dry-run".
func TestDryRunTakenAsTheValueOfAnOptionNeverRunsTheCommand(t *testing.T) {
	for _, args := range [][]string{
		{"act", "--name", "--dry-run"},
		{"act", "-n", "--dry-run"},
		{"act", "--name", "--dry-run=true"},
		{"act", "--name", "--dry-run=perhaps"},
		{"act", "--hosts", "--dry-run"},
		{"act", "--hosts", "example.org", "--hosts", "--dry-run"},
		{"act", "--label", "--dry-run=true"},
		{"act", "--note", "--dry-run"},
		{"act", "--mode", "--dry-run"},
		// One dash: the letters after -d become the value of --device.
		{"act", "-dry-run"},
		{"act", "--dry-run=false", "--name", "--dry-run"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var ran, dryRun bool

			got := execute(args, withOptionsOfEveryKind(&ran, &dryRun))

			if ran || got != dryRunNotRead {
				t.Errorf("ran = %v, %+v; want %+v", ran, got, dryRunNotRead)
			}
		})
	}
}

// passesOnWithOptions returns the command of withOptionsOfEveryKind, set up
// to take arguments and to pass on what stands after "--".
func passesOnWithOptions(ran, dryRun *bool) *cobra.Command {
	command := withOptionsOfEveryKind(ran, dryRun)
	command.Args = nil
	return command
}

// An option that needs a value takes a "--" as that value too. Such a "--"
// does not end the options: a --dry-run behind it that another option took
// is still a dry run the user asked for.
func TestDryRunTakenAsAValueBehindADoubleDashThatWasAValueNeverRunsTheCommand(t *testing.T) {
	for _, args := range [][]string{
		{"act", "--name", "--", "--note", "--dry-run"},
		{"act", "--name", "--", "-n", "--dry-run"},
		{"act", "--hosts", "--", "--hosts", "--dry-run=true"},
		// Both: a "--" that is a value, and a later one that ends the options.
		{"act", "--name", "--", "--note", "--dry-run", "--", "ls"},
		{"act", "box", "--name", "--", "--note", "--dry-run", "--", "ls", "--dry-run"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var ran, dryRun bool

			got := execute(args, passesOnWithOptions(&ran, &dryRun))

			if ran || got != dryRunNotRead {
				t.Errorf("ran = %v, %+v; want %+v", ran, got, dryRunNotRead)
			}
		})
	}
}

// Behind the "--" that ends the options, --dry-run belongs to what the
// arguments are passed on to, also when an earlier "--" was a value.
func TestDryRunBehindTheDoubleDashThatEndsTheOptionsIsPassedOn(t *testing.T) {
	for _, tc := range []struct {
		args       []string
		wantDryRun bool
	}{
		{[]string{"act", "box", "--", "ls", "--dry-run"}, false},
		// What is passed on can hold a "--" of its own.
		{[]string{"act", "box", "--", "ls", "--dry-run", "--", "x"}, false},
		{[]string{"act", "--name", "--", "box", "--", "ls", "--dry-run"}, false},
		// Two in a row: the first is the value of --name, the second ends
		// the options.
		{[]string{"act", "--name", "--", "--", "--note", "--dry-run"}, false},
		// A "--dry-run=false" behind the end of the options switches
		// nothing off.
		{[]string{"act", "--dry-run", "--name", "--", "--", "--dry-run=false"}, true},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			var ran, dryRun bool

			got := execute(tc.args, passesOnWithOptions(&ran, &dryRun))

			if !ran || dryRun != tc.wantDryRun || got != (execution{}) {
				t.Errorf("ran = %v, dry run = %v, %+v; want the command run, dry run = %v", ran, dryRun, got, tc.wantDryRun)
			}
		})
	}
}

// The same for a command that stops reading options at its first argument:
// the "--" behind that argument is an argument, and it still marks where
// the words begin that are passed on.
func TestDoubleDashThatWasAValueDoesNotEndTheOptionsOfACommandThatStopsAtItsFirstArgument(t *testing.T) {
	stopsAtItsFirstArgument := func(ran, dryRun *bool) *cobra.Command {
		command := passesOnWithOptions(ran, dryRun)
		command.Flags().SetInterspersed(false)
		return command
	}
	t.Run("refused", func(t *testing.T) {
		var ran, dryRun bool

		got := execute([]string{"act", "--name", "--", "--note", "--dry-run", "box", "--", "ls"}, stopsAtItsFirstArgument(&ran, &dryRun))

		if ran || got != dryRunNotRead {
			t.Errorf("ran = %v, %+v; want %+v", ran, got, dryRunNotRead)
		}
	})
	for _, args := range [][]string{
		{"act", "--name", "--", "box", "--", "ls", "--dry-run"},
		// What is passed on can hold a "--" of its own: the first one
		// behind the argument counts.
		{"act", "--name", "--", "box", "--", "ls", "--dry-run", "--", "x"},
	} {
		t.Run("passed on: "+strings.Join(args, " "), func(t *testing.T) {
			var ran, dryRun bool

			got := execute(args, stopsAtItsFirstArgument(&ran, &dryRun))

			if !ran || dryRun || got != (execution{}) {
				t.Errorf("ran = %v, dry run = %v, %+v; want the command run for real", ran, dryRun, got)
			}
		})
	}
}

// The place of the "--" that ends the options is worked out from what cobra
// read. If that does not fit the typed words, every word counts, so that no
// --dry-run among them is overlooked.
func TestEveryTypedWordCountsWhenCobraReadAnotherCommandLine(t *testing.T) {
	read := &cobra.Command{Use: "act"}
	if err := read.ParseFlags([]string{"box", "--", "ls"}); err != nil {
		t.Fatal(err)
	}
	for _, typed := range [][]string{
		{"act", "--name", "--dry-run"},
		{"--dry-run"},
		{},
	} {
		if got := optionWords(read, typed); !slices.Equal(got, typed) {
			t.Errorf("optionWords(%q) = %q, want every word", typed, got)
		}
	}
	if got, want := optionWords(read, []string{"act", "box", "--", "ls"}), []string{"act", "box"}; !slices.Equal(got, want) {
		t.Errorf("optionWords of the command line cobra read = %q, want %q", got, want)
	}

	// A command that read two command lines still has the count of the
	// first, which puts the place behind the end of the second.
	readTwice := &cobra.Command{Use: "act"}
	for _, line := range [][]string{{"box", "crate", "--", "ls"}, {"box"}} {
		if err := readTwice.ParseFlags(line); err != nil {
			t.Fatal(err)
		}
	}
	typed := []string{"act", "box", "--dry-run"}
	if got := optionWords(readTwice, typed); !slices.Equal(got, typed) {
		t.Errorf("optionWords(%q) after two command lines = %q, want every word", typed, got)
	}
}

// Every --dry-run word that an option took as its value is a word the user
// typed and cobra did not read as the option, whatever the word says and
// whatever else stands on the command line. A "--dry-run=false" that was a
// value switches nothing off, and a --dry-run that cobra did read does not
// make up for one that it did not.
func TestAnyDryRunWordTakenAsAValueNeverRunsTheCommand(t *testing.T) {
	for _, args := range [][]string{
		{"act", "--name", "--dry-run", "--note", "--dry-run=false"},
		{"act", "--name", "--dry-run", "--dry-run=false"},
		{"act", "--name", "--dry-run=false"},
		{"act", "--note", "--dry-run=false", "--name", "--dry-run"},
		{"act", "--name", "--dry-run", "--dry-run"},
		{"act", "--dry-run", "--name", "--dry-run=false"},
		{"--dry-run", "act", "--name", "--dry-run=false"},
		{"--dry-run=false", "act", "--name", "--dry-run", "--dry-run=false"},
		{"act", "--name", "--dry-run", "--note", "--dry-run=false", "--", "ls"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var ran, dryRun bool

			got := execute(args, passesOnWithOptions(&ran, &dryRun))

			if ran || got != dryRunNotRead {
				t.Errorf("ran = %v, %+v; want %+v", ran, got, dryRunNotRead)
			}
		})
	}
}

// underscoresForDashes teaches the options of cmd a second spelling, as
// pflag's SetNormalizeFunc allows: "--dry_run" for "--dry-run". The package
// comment does not provide for that.
func underscoresForDashes(cmd *cobra.Command) *cobra.Command {
	cmd.Flags().SetNormalizeFunc(func(_ *pflag.FlagSet, name string) pflag.NormalizedName {
		return pflag.NormalizedName(strings.ReplaceAll(name, "_", "-"))
	})
	return cmd
}

// showsDryRunWithName returns a made-up command "act" that changes
// something, has a text option --name and records in ran whether it ran.
func showsDryRunWithName(ran *bool) *cobra.Command {
	command := showsDryRun(&cobra.Command{
		Use:  "act [options]",
		Args: noArguments,
		RunE: func(cmd *cobra.Command, args []string) error {
			*ran = true
			return nil
		},
	})
	command.Flags().String("name", "", "")
	return command
}

// A --dry-run in a spelling that cobra reads as the option is a --dry-run
// word like any other. Left uncounted, one that was read would make up for
// one that an option took as its value.
func TestDryRunInAnotherSpellingCountsAsADryRunWord(t *testing.T) {
	for _, args := range [][]string{
		{"act", "--dry_run=false", "--name", "--dry-run"},
		{"act", "--name", "--dry-run", "--dry_run=false"},
		{"act", "--name", "--dry_run"},
		{"act", "--name", "--dry_run=false", "--dry-run"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var ran, dryRun bool

			got := execute(args, underscoresForDashes(withOptionsOfEveryKind(&ran, &dryRun)))

			if ran || got != dryRunNotRead {
				t.Errorf("ran = %v, %+v; want %+v", ran, got, dryRunNotRead)
			}
		})
	}
	for _, tc := range []struct {
		args       []string
		wantDryRun bool
	}{
		{[]string{"act", "--dry_run"}, true},
		{[]string{"act", "--dry_run", "--dry-run=false"}, false},
		{[]string{"act", "--dry_run=false", "--dry-run"}, true},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			var ran, dryRun bool

			got := execute(tc.args, underscoresForDashes(withOptionsOfEveryKind(&ran, &dryRun)))

			if !ran || dryRun != tc.wantDryRun || got != (execution{}) {
				t.Errorf("ran = %v, dry run = %v, %+v; want the command run, dry run = %v", ran, dryRun, got, tc.wantDryRun)
			}
		})
	}
	// The other spelling does not switch off a --dry-run in the option's own
	// spelling: the last word spelled --dry-run asks, and the option is off.
	t.Run("act --dry-run --dry_run=false", func(t *testing.T) {
		var ran, dryRun bool

		got := execute([]string{"act", "--dry-run", "--dry_run=false"}, underscoresForDashes(withOptionsOfEveryKind(&ran, &dryRun)))

		if ran || got != noDryRun {
			t.Errorf("ran = %v, %+v; want %+v", ran, got, noDryRun)
		}
	})
	t.Run("the spelling of the command above", func(t *testing.T) {
		for _, args := range [][]string{
			{"group", "--dry_run=false", "act", "--name", "--dry-run"},
			// Only the count refuses this one: the last word says false.
			{"group", "--dry_run=false", "act", "--name", "--dry-run", "--dry-run=false"},
		} {
			var ran, dryRun bool
			command := showsDryRun(recordingCommand(&ran, &dryRun))
			command.Flags().String("name", "", "")

			got := execute(args, underscoresForDashes(groupAbove(command)))

			if want := dryRunNotReadBy("prompt-jail group act"); ran || got != want {
				t.Errorf("%q: ran = %v, %+v; want %+v", args, ran, got, want)
			}
		}
	})
	// A spelling function can also change the name under which cobra keeps
	// the option. A word still counts by the option it stands for.
	t.Run("a spelling that renames the option", func(t *testing.T) {
		underscores := func(cmd *cobra.Command) *cobra.Command {
			cmd.Flags().SetNormalizeFunc(func(_ *pflag.FlagSet, name string) pflag.NormalizedName {
				return pflag.NormalizedName(strings.ReplaceAll(name, "-", "_"))
			})
			return cmd
		}
		var ran, dryRun bool
		if got := execute([]string{"act", "--name", "--dry-run"}, underscores(withOptionsOfEveryKind(&ran, &dryRun))); ran || got != dryRunNotRead {
			t.Errorf("act --name --dry-run: ran = %v, %+v; want %+v", ran, got, dryRunNotRead)
		}
		ran, dryRun = false, false
		if got := execute([]string{"act", "--name", "box", "--dry-run"}, underscores(showsDryRunWithName(&ran))); !ran || got != (execution{}) {
			t.Errorf("act --name box --dry-run: ran = %v, %+v; want the command run with exit code 0", ran, got)
		}
	})
	// cobra's own way to the same setting reaches every command below.
	t.Run("a spelling for every command below", func(t *testing.T) {
		for _, args := range [][]string{
			{"group", "--dry_run=false", "act", "--name", "--dry-run"},
			{"group", "act", "--name", "--dry-run", "--dry_run=false"},
		} {
			var ran, dryRun bool
			command := showsDryRun(recordingCommand(&ran, &dryRun))
			command.Flags().String("name", "", "")
			group := groupAbove(command)
			group.SetGlobalNormalizationFunc(func(_ *pflag.FlagSet, name string) pflag.NormalizedName {
				return pflag.NormalizedName(strings.ReplaceAll(name, "_", "-"))
			})

			got := execute(args, group)

			if want := dryRunNotReadBy("prompt-jail group act"); ran || got != want {
				t.Errorf("%q: ran = %v, %+v; want %+v", args, ran, got, want)
			}
		}
	})
}

// These settings give the shared option a second name or a short letter.
// A word with the letter would set the option without being counted as a
// --dry-run word; a second long name is counted and is refused all the
// same. Both need the option or its value, which a command reaches only on
// purpose.
var settingsThatRenameDryRun = map[string]func(root, cmd *cobra.Command){
	"a second name for the option": func(root, cmd *cobra.Command) {
		cmd.Flags().VarPF(root.PersistentFlags().Lookup("dry-run").Value, "simulate", "", "")
	},
	"a second name with a letter": func(root, cmd *cobra.Command) {
		cmd.Flags().VarPF(root.PersistentFlags().Lookup("dry-run").Value, "simulate", "s", "")
	},
	"a letter for the option": func(root, cmd *cobra.Command) {
		root.PersistentFlags().Lookup("dry-run").Shorthand = "y"
	},
}

func TestCommandThatRenamesTheDryRunOptionNeverRunsUnlessItOnlyReads(t *testing.T) {
	for name, setting := range settingsThatRenameDryRun {
		for _, args := range [][]string{
			{"act"},
			{"act", "--name", "--dry-run", "--simulate=false"},
			{"act", "--name", "--dry-run", "-s=false"},
			{"act", "--name", "--dry-run", "-y=false"},
			{"act", "-y"},
		} {
			t.Run(name+": "+strings.Join(args, " "), func(t *testing.T) {
				var ran, dryRun bool
				root, command := newRootCommand(), withOptionsOfEveryKind(&ran, &dryRun)
				setting(root, command)

				got := executeOn(root, args, command)

				// Refused by the check, or as a command line that was not
				// understood; never run.
				if ran || got.exitCode == 0 {
					t.Errorf("ran = %v, %+v; want the command refused", ran, got)
				}
			})
		}
		t.Run(name+": refused by the check", func(t *testing.T) {
			var ran, dryRun bool
			root, command := newRootCommand(), withOptionsOfEveryKind(&ran, &dryRun)
			setting(root, command)

			got := executeOn(root, []string{"act"}, command)

			if ran || got.exitCode != 1 || !strings.Contains(got.stderr, "it was not run") {
				t.Errorf("ran = %v, %+v; want the command refused with exit code 1", ran, got)
			}
		})
		t.Run(name+": a command that only reads", func(t *testing.T) {
			var ran, dryRun bool
			root, command := newRootCommand(), readOnly(recordingCommand(&ran, &dryRun))
			setting(root, command)

			got := executeOn(root, []string{"act"}, command)

			if !ran || got != (execution{}) {
				t.Errorf("ran = %v, %+v; want the command run with exit code 0", ran, got)
			}
		})
	}
}

// A command that sets the option itself, which no command that follows the
// package comment does, can make the two counts even: one --dry-run word
// that was typed and not read, one setting that was not typed. The command
// still does not run for real, because the last --dry-run word the user
// typed asks for a dry run and the option is off.
func TestLastDryRunWordTypedIsNeverOverruledByACommandThatSetsTheOption(t *testing.T) {
	setsTheOption := func(ran, dryRun *bool) *cobra.Command {
		command := withOptionsOfEveryKind(ran, dryRun)
		command.Args = func(cmd *cobra.Command, args []string) error {
			return cmd.Flags().Set("dry-run", "false")
		}
		return command
	}
	for _, args := range [][]string{
		{"act", "--name", "--dry-run"},
		{"act", "--name", "--dry-run=true"},
		{"act", "--name", "--dry-run=perhaps"},
		{"act", "--note", "--dry-run=false", "--name", "--dry-run", "--dry-run=false"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var ran, dryRun bool

			got := execute(args, setsTheOption(&ran, &dryRun))

			if ran || got.exitCode == 0 {
				t.Errorf("ran = %v, %+v; want the command refused", ran, got)
			}
		})
	}
	t.Run("refused as a dry run that would run for real", func(t *testing.T) {
		var ran, dryRun bool

		got := execute([]string{"act", "--name", "--dry-run"}, setsTheOption(&ran, &dryRun))

		if ran || got != noDryRun {
			t.Errorf("ran = %v, %+v; want %+v", ran, got, noDryRun)
		}
	})
}

// forReal is an option value that hands its value on, negated, to the value
// of the option --dry-run: a way to set that option which renamesDryRun
// cannot see, because the value is of another kind.
type forReal struct{ dryRun pflag.Value }

func (f forReal) String() string { return "" }
func (f forReal) Type() string   { return "bool" }
func (f forReal) Set(value string) error {
	on, err := strconv.ParseBool(value)
	if err != nil {
		return err
	}
	return f.dryRun.Set(strconv.FormatBool(!on))
}

// Whatever a command did to the option by the time the check runs, and in
// whatever spelling cobra read it: when the last word that is spelled
// --dry-run asks for a dry run, the command does not run for real. This
// half of the floor asks cobra nothing.
func TestLastWordSpelledDryRunIsNeverOverruled(t *testing.T) {
	t.Run("an option that sets --dry-run, and a second spelling", func(t *testing.T) {
		for _, args := range [][]string{
			{"act", "--name", "--dry-run", "--for-real", "--dry_run=false"},
			{"--dry-run", "act", "--name", "--dry_run=false", "--for-real"},
		} {
			var ran, dryRun bool
			root, command := newRootCommand(), underscoresForDashes(withOptionsOfEveryKind(&ran, &dryRun))
			option := command.Flags().VarPF(forReal{root.PersistentFlags().Lookup("dry-run").Value}, "for-real", "", "")
			option.NoOptDefVal = "true"

			got := executeOn(root, args, command)

			if ran || got != noDryRun {
				t.Errorf("%q: ran = %v, %+v; want %+v", args, ran, got, noDryRun)
			}
		}
	})
	t.Run("an Args check that sets --dry-run, and a second spelling", func(t *testing.T) {
		for _, args := range [][]string{
			{"act", "--dry-run", "--name", "--dry_run=false"},
			// The slip with one dash is spelled --dry-run too.
			{"act", "-dry-run", "--dry_run=false"},
			// Here the other half of the floor refuses: the last word that
			// counts asks, and no word is spelled --dry-run.
			{"act", "--name", "--dry_run"},
		} {
			var ran, dryRun bool
			command := underscoresForDashes(withOptionsOfEveryKind(&ran, &dryRun))
			command.Args = func(cmd *cobra.Command, args []string) error {
				return cmd.Flags().Set("dry-run", "false")
			}

			got := execute(args, command)

			if ran || got != noDryRun {
				t.Errorf("%q: ran = %v, %+v; want %+v", args, ran, got, noDryRun)
			}
		}
	})
}

// The comparison refuses in the other direction too: here a command sets
// the option itself, which no command that follows the package comment
// does.
func TestDryRunReadMoreOftenThanItWasTypedNeverRunsTheCommand(t *testing.T) {
	var ran, dryRun bool
	command := showsDryRun(recordingCommand(&ran, &dryRun))
	command.Args = func(cmd *cobra.Command, args []string) error {
		return cmd.Flags().Set("dry-run", "false")
	}

	got := execute([]string{"act", "--dry-run"}, command)

	want := execution{
		stderr:   `prompt-jail: "prompt-jail act" read --dry-run more often than it stands on the command line, so prompt-jail cannot tell what was asked; it was not run` + "\n",
		exitCode: 1,
	}
	if ran || got != want {
		t.Errorf("ran = %v, %+v; want %+v", ran, got, want)
	}
}

// Below a command group, cobra reads the command line in three steps: the
// words before "group", those between "group" and "act", and those behind
// "act".
func TestDryRunWordsAreCountedOverEveryStepInWhichCobraReadsTheCommandLine(t *testing.T) {
	for _, tc := range []struct {
		args       []string
		wantDryRun bool
	}{
		{[]string{"--dry-run", "group", "--dry-run=false", "act", "--dry-run"}, true},
		{[]string{"--dry-run", "group", "--dry-run", "act", "--dry-run=false"}, false},
		{[]string{"group", "--dry-run", "act"}, true},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			var ran, dryRun bool

			got := execute(tc.args, groupAbove(showsDryRun(recordingCommand(&ran, &dryRun))))

			if !ran || dryRun != tc.wantDryRun || got != (execution{}) {
				t.Errorf("ran = %v, dry run = %v, %+v; want the command run, dry run = %v", ran, dryRun, got, tc.wantDryRun)
			}
		})
	}
	t.Run("refused", func(t *testing.T) {
		var ran, dryRun bool
		command := showsDryRun(recordingCommand(&ran, &dryRun))
		command.Flags().String("name", "", "")

		got := execute([]string{"--dry-run", "group", "--dry-run", "act", "--name", "--dry-run=false"}, groupAbove(command))

		want := dryRunNotReadBy("prompt-jail group act")
		if ran || got != want {
			t.Errorf("ran = %v, %+v; want %+v", ran, got, want)
		}
	})
}

// cobra checks the arguments of a command and reads its options before the
// dry-run check runs, so an Args check and the function of an option have
// run by the time a command line is refused. The package comment therefore
// rules that they change nothing. This test fails if cobra changes that
// order; correct the texts then.
func TestArgsCheckAndFunctionsOfOptionsRunBeforeACommandLineIsRefused(t *testing.T) {
	var ran, dryRun, argsChecked, optionRead bool
	command := showsDryRun(recordingCommand(&ran, &dryRun))
	command.Args = func(cmd *cobra.Command, args []string) error {
		argsChecked = true
		return nil
	}
	command.Flags().String("name", "", "")
	command.Flags().Func("note", "", func(string) error {
		optionRead = true
		return nil
	})

	got := execute([]string{"act", "--note", "x", "--name", "--dry-run"}, command)

	if ran || got != dryRunNotRead {
		t.Errorf("ran = %v, %+v; want %+v", ran, got, dryRunNotRead)
	}
	if !argsChecked || !optionRead {
		t.Errorf("Args check ran = %v, function of --note ran = %v; want both run before the refusal", argsChecked, optionRead)
	}
}

// The check reads the command line as typed from the context of the
// command. A command that replaced its context has lost it.
func TestCommandThatLostItsCommandLineNeverRunsUnlessItOnlyReads(t *testing.T) {
	withItsOwnContext := func(cmd *cobra.Command) *cobra.Command {
		cmd.SetContext(context.Background())
		return cmd
	}
	for _, args := range [][]string{{"act"}, {"act", "--dry-run"}, {"act", "--name", "--dry-run"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var ran, dryRun bool

			got := execute(args, withItsOwnContext(withOptionsOfEveryKind(&ran, &dryRun)))

			want := execution{
				stderr:   `prompt-jail: "prompt-jail act" does not have the command line it was called with, so prompt-jail cannot tell whether --dry-run was given; it was not run` + "\n",
				exitCode: 1,
			}
			if ran || got != want {
				t.Errorf("ran = %v, %+v; want %+v", ran, got, want)
			}
		})
	}
	t.Run("a command that only reads", func(t *testing.T) {
		var ran, dryRun bool

		got := execute([]string{"act"}, withItsOwnContext(readOnly(recordingCommand(&ran, &dryRun))))

		if !ran || got != (execution{}) {
			t.Errorf("ran = %v, %+v; want the command run with exit code 0", ran, got)
		}
	})
}

func TestDryRunCheckLeavesOtherCommandLinesAlone(t *testing.T) {
	for _, tc := range []struct {
		args       []string
		wantDryRun bool
	}{
		{[]string{"act", "--name", "box", "--dry-run"}, true},
		{[]string{"--dry-run", "act", "--name", "box"}, true},
		// The text given to an option on purpose, in one word.
		{[]string{"act", "--name=--dry-run"}, false},
		{[]string{"act", "--name=--dry-run=false", "--dry-run"}, true},
		// As cobra reads it, the last --dry-run decides.
		{[]string{"act", "--dry-run", "--dry-run=false"}, false},
		{[]string{"act", "--dry-run=false", "--dry-run"}, true},
		// The same when cobra reads the words in two steps: those before
		// the command's name first.
		{[]string{"--dry-run", "act", "--dry-run=false"}, false},
		{[]string{"--dry-run=false", "act", "--dry-run"}, true},
		{[]string{"--dry-run", "--dry-run=false", "act", "--name", "box", "--dry-run"}, true},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			var ran, dryRun bool

			got := execute(tc.args, withOptionsOfEveryKind(&ran, &dryRun))

			if !ran || dryRun != tc.wantDryRun || got != (execution{}) {
				t.Errorf("ran = %v, dry run = %v, %+v; want the command run, dry run = %v", ran, dryRun, got, tc.wantDryRun)
			}
		})
	}
}

// Every command of the program must follow the rules that only its
// declaration can show. The end-to-end tests cannot see a missing
// declaration: they try --dry-run together with --help, which is shown
// before the check runs.
func TestEveryCommandFollowsTheRulesForDryRunsAndOptions(t *testing.T) {
	root := newRootCommand()
	root.InitDefaultHelpCmd() // adds the help command to the tree, as running does

	for _, problem := range ruleBreaches(root) {
		t.Error(problem)
	}
}

// Each made-up command here breaks one rule. Only their own breaches are
// compared, so this test fails when the walk is wrong, not when a real
// command breaks a rule.
func TestRuleBreachesAreFound(t *testing.T) {
	var ran, dryRun bool
	named := func(name string, cmd *cobra.Command) *cobra.Command {
		cmd.Use = name
		return cmd
	}
	hiding := named("hiding", showsDryRun(recordingCommand(&ran, &dryRun)))
	hiding.DisableFlagParsing = true
	sharing := commandGroup(&cobra.Command{Use: "sharing"})
	sharing.PersistentFlags().String("server", "", "")
	replacing := named("replacing", readOnly(recordingCommand(&ran, &dryRun)))
	replacing.Flags().String("output", "", "")
	detached := named("detached", showsDryRun(recordingCommand(&ran, &dryRun)))
	detached.SetContext(context.Background())
	hooked := named("hooked", showsDryRun(recordingCommand(&ran, &dryRun)))
	hooked.PostRun = func(_ *cobra.Command, _ []string) {}
	for _, tc := range []struct {
		command *cobra.Command
		want    string
	}{
		{
			named("undeclared", recordingCommand(&ran, &dryRun)),
			`"prompt-jail undeclared" is declared neither readOnly nor showsDryRun, so --dry-run refuses it`,
		},
		{
			named("both", showsDryRun(readOnly(recordingCommand(&ran, &dryRun)))),
			`"prompt-jail both" is declared both readOnly and showsDryRun; it is one or the other`,
		},
		{
			hiding,
			`"prompt-jail hiding" changes something, and it or a command above it is set up so that --dry-run could go unnoticed on its command line; see hidesDryRun`,
		},
		{
			sharing,
			`"prompt-jail sharing" defines options for its commands to inherit; only the root command does that`,
		},
		{
			replacing,
			`"prompt-jail replacing" has an option called --output of its own, which replaces the option every command accepts`,
		},
		{
			detached,
			`"prompt-jail detached" changes something and its constructor called SetContext, so it lost the command line as typed and never runs`,
		},
		{
			hooked,
			`"prompt-jail hooked" changes something and "prompt-jail hooked" has a hook that would also run in a dry run`,
		},
	} {
		t.Run(tc.command.Name(), func(t *testing.T) {
			newRootCommand().AddCommand(tc.command)

			got := ruleBreaches(tc.command)

			if !slices.Equal(got, []string{tc.want}) {
				t.Errorf("ruleBreaches =\n%s\nwant\n%s", strings.Join(got, "\n"), tc.want)
			}
		})
	}
}

func TestRuleBreachesFindARootPostRunHook(t *testing.T) {
	root := newRootCommand()
	root.PersistentPostRun = func(_ *cobra.Command, _ []string) {}
	cmd := showsDryRun(&cobra.Command{Use: "change"})
	root.AddCommand(cmd)

	want := `"prompt-jail change" changes something and "prompt-jail" has a hook that would also run in a dry run`
	if got := ruleBreaches(cmd); !slices.Equal(got, []string{want}) {
		t.Errorf("ruleBreaches = %q, want %q", got, want)
	}
}

// ruleBreaches walks cmd and the commands below it and returns one line for
// each breach of a rule of the package comment's "Adding a command".
func ruleBreaches(cmd *cobra.Command) []string {
	var breaches []string
	breach := func(format string, args ...any) {
		breaches = append(breaches, fmt.Sprintf("%q ", cmd.CommandPath())+fmt.Sprintf(format, args...))
	}
	readsOnly, shows := declared(cmd, readOnlyAnnotation), declared(cmd, showsDryRunAnnotation)
	switch {
	case !readsOnly && !shows:
		breach("is declared neither readOnly nor showsDryRun, so --dry-run refuses it")
	case readsOnly && shows:
		breach("is declared both readOnly and showsDryRun; it is one or the other")
	}
	if !readsOnly && hidesDryRun(cmd) {
		breach("changes something, and it or a command above it is set up so that --dry-run could go unnoticed on its command line; see hidesDryRun")
	}
	if !readsOnly && cmd.Context() != nil {
		// Before a run, only a constructor can have given cmd a context.
		breach("changes something and its constructor called SetContext, so it lost the command line as typed and never runs")
	}
	if !readsOnly {
		for parent := cmd; parent != nil; parent = parent.Parent() {
			// The root's PersistentPreRunE only checks the command line.
			if parent.PreRun != nil || parent.PreRunE != nil || parent.PersistentPreRun != nil ||
				(parent.HasParent() && parent.PersistentPreRunE != nil) ||
				parent.PostRun != nil || parent.PostRunE != nil || parent.PersistentPostRun != nil || parent.PersistentPostRunE != nil {
				breaches = append(breaches, fmt.Sprintf("%q changes something and %q has a hook that would also run in a dry run", cmd.CommandPath(), parent.CommandPath()))
			}
		}
	}
	if cmd.HasParent() {
		if cmd.HasPersistentFlags() {
			breach("defines options for its commands to inherit; only the root command does that")
		}
		cmd.Root().PersistentFlags().VisitAll(func(shared *pflag.Flag) {
			if cmd.LocalFlags().Lookup(shared.Name) != nil {
				breach("has an option called --%s of its own, which replaces the option every command accepts", shared.Name)
			}
		})
	}
	for _, child := range cmd.Commands() {
		breaches = append(breaches, ruleBreaches(child)...)
	}
	return breaches
}
