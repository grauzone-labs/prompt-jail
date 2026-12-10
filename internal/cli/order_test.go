package cli

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// sandboxCommand returns a made-up command called name that takes the name
// of a sandbox and has an on/off option --force, as several later commands
// will. It records in ran which command ran on which sandbox.
func sandboxCommand(name string, ran *[]string) *cobra.Command {
	command := readOnly(&cobra.Command{
		Use: name + " <sandbox> [options]",
		RunE: func(cmd *cobra.Command, args []string) error {
			*ran = append(*ran, name+" "+strings.Join(args, " "))
			return nil
		},
	})
	command.Flags().Bool("force", false, "")
	return command
}

// cobra assumes that an option it does not know yet takes a value, skips the
// next word and takes the word after it as the command. With an on/off
// option before the command name, "--force make drop" would run drop on a
// sandbox called make.
func TestOptionOfACommandBeforeItsNameNeverRunsAnotherCommand(t *testing.T) {
	for _, args := range [][]string{
		{"--force", "make", "drop"},
		{"--force", "drop", "make"},
		{"--force", "make", "demo"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var ran []string

			got := execute(args, sandboxCommand("make", &ran), sandboxCommand("drop", &ran))

			want := execution{
				stderr:   `prompt-jail: unknown option "--force"` + "\n" + `Run "prompt-jail --help" for usage.` + "\n",
				exitCode: 2,
			}
			if len(ran) > 0 || got != want {
				t.Errorf("ran %q, %+v; want nothing run and %+v", ran, got, want)
			}
		})
	}
}

func TestOptionOfACommandAfterItsNameRunsThatCommand(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"make", "drop", "--force"}, "make drop"},
		{[]string{"make", "--force", "drop"}, "make drop"},
		{[]string{"--dry-run", "drop", "make", "--force"}, "drop make"},
		{[]string{"--output", "json", "make", "demo"}, "make demo"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			var ran []string

			got := execute(tc.args, sandboxCommand("make", &ran), sandboxCommand("drop", &ran))

			if len(ran) != 1 || ran[0] != tc.want || got != (execution{}) {
				t.Errorf("ran %q, %+v; want %q run with exit code 0", ran, got, tc.want)
			}
		})
	}
}

// boxWithOption returns the made-up command "box" with an on/off option
// --all of its own, which its command "open" does not have.
func boxWithOption() *cobra.Command {
	box := boxGroup()
	box.Flags().Bool("all", false, "")
	return box
}

// cobra takes a "--" before the name of a command for an option that takes
// a value, skips the next word and takes the word after it as the command:
// "-- x drop box" would run drop on the sandbox called box.
func TestCommandNameAfterTheEndOfTheOptionsNeverRuns(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		message string
		help    string
	}{
		{[]string{"--", "x", "drop", "box"}, `"--" cannot stand before the command "drop"`, "prompt-jail --help"},
		{[]string{"--", "make", "drop", "box"}, `"--" cannot stand before the command "drop"`, "prompt-jail --help"},
		{[]string{"--", "--dry-run", "drop", "box"}, `"--" cannot stand before the command "drop"`, "prompt-jail --help"},
		{[]string{"--dry-run", "--", "x", "drop", "box"}, `"--" cannot stand before the command "drop"`, "prompt-jail --help"},
		{[]string{"--", "x", "drop", "box", "--", "y"}, `"--" cannot stand before the command "drop"`, "prompt-jail --help"},
		{[]string{"box", "--", "x", "open"}, `"--" cannot stand before the command "open"`, "prompt-jail box --help"},
		{[]string{"--", "x", "box", "open"}, `"--" cannot stand before the command "box"`, "prompt-jail --help"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			var ran []string

			got := execute(tc.args, sandboxCommand("make", &ran), sandboxCommand("drop", &ran), boxGroup())

			want := execution{
				stderr:   "prompt-jail: " + tc.message + "\n" + `Run "` + tc.help + `" for usage.` + "\n",
				exitCode: 2,
			}
			if len(ran) > 0 || got != want {
				t.Errorf("ran %q, %+v; want nothing run and %+v", ran, got, want)
			}
		})
	}
}

// A "--" can also be the value of an option that takes text. The word that
// cobra skips behind it is lost all the same. The made-up "box" here has
// such an option for its commands to inherit, which the package comment
// rules out for a real command. An option of box's own would be refused
// before "open" in any case, as an option that only the command above has;
// with an inherited one, the "--" is the only thing wrong.
func TestCommandNameAfterAnEndOfTheOptionsThatAnOptionTookNeverRuns(t *testing.T) {
	box := boxGroup()
	box.PersistentFlags().String("label", "", "")

	got := execute([]string{"box", "--label", "--", "x", "open"}, box)

	want := execution{
		stderr:   `prompt-jail: "--" cannot stand before the command "open"` + "\n" + `Run "prompt-jail box --help" for usage.` + "\n",
		exitCode: 2,
	}
	if got != want {
		t.Errorf("%+v, want %+v", got, want)
	}
}

func TestEndOfTheOptionsAfterTheCommandNameIsPassedToTheCommand(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"make", "--", "drop"}, "make drop"},
		{[]string{"make", "--", "--force"}, "make --force"},
		{[]string{"--dry-run", "drop", "box", "--", "x", "make"}, "drop box x make"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			var ran []string

			got := execute(tc.args, sandboxCommand("make", &ran), sandboxCommand("drop", &ran))

			if len(ran) != 1 || ran[0] != tc.want || got != (execution{}) {
				t.Errorf("ran %q, %+v; want %q run with exit code 0", ran, got, tc.want)
			}
		})
	}
}

// An option of a command's own that stands before the name of one of its
// commands is read and then lost: "--version drop box" would run drop, and
// nothing would show the version.
func TestOwnOptionOfACommandBeforeTheNameOfOneOfItsCommandsNeverRunsThatCommand(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		message string
		help    string
	}{
		{[]string{"--version", "drop", "box"}, `option --version cannot stand before the command "drop"`, "prompt-jail --help"},
		{[]string{"--version=false", "drop", "box"}, `option --version cannot stand before the command "drop"`, "prompt-jail --help"},
		{[]string{"--dry-run", "--version", "box", "open"}, `option --version cannot stand before the command "box"`, "prompt-jail --help"},
		{[]string{"box", "--all", "open"}, `option --all cannot stand before the command "open"`, "prompt-jail box --help"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			var ran []string

			got := execute(tc.args, sandboxCommand("drop", &ran), boxWithOption())

			want := execution{
				stderr:   "prompt-jail: " + tc.message + "\n" + `Run "` + tc.help + `" for usage.` + "\n",
				exitCode: 2,
			}
			if len(ran) > 0 || got != want {
				t.Errorf("ran %q, %+v; want nothing run and %+v", ran, got, want)
			}
		})
	}
}

// boxAndOpenWithOption returns boxWithOption whose command "open" has an
// option --all of its own as well.
func boxAndOpenWithOption() *cobra.Command {
	box := boxWithOption()
	box.Commands()[0].Flags().Bool("all", false, "")
	return box
}

// The command that runs may have an option of the same name. The one typed
// before its name is still the option of the command above, and still lost.
func TestOwnOptionBeforeACommandNameIsLostAlsoWhenThatCommandHasOneOfTheSameName(t *testing.T) {
	before := execute([]string{"box", "--all", "open"}, boxAndOpenWithOption())

	want := execution{
		stderr:   `prompt-jail: option --all cannot stand before the command "open"` + "\n" + `Run "prompt-jail box --help" for usage.` + "\n",
		exitCode: 2,
	}
	if before != want {
		t.Errorf("box --all open: %+v, want %+v", before, want)
	}
	if after := execute([]string{"box", "open", "--all"}, boxAndOpenWithOption()); after != (execution{}) {
		t.Errorf("box open --all: %+v, want open run with exit code 0", after)
	}
}

func TestOptionEveryCommandAcceptsMayStandBeforeAnyCommandName(t *testing.T) {
	for _, args := range [][]string{
		{"--dry-run", "box", "open"},
		{"box", "--dry-run", "open"},
		{"box", "--output", "json", "open"},
		{"--output=json", "box", "--dry-run=false", "open"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			if got := execute(args, boxWithOption()); got != (execution{}) {
				t.Errorf("%+v, want box open run with exit code 0", got)
			}
		})
	}
}
