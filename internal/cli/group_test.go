package cli

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// These tests show what commandGroup does on a command that is made up, so
// that they do not depend on the commands of the program: "box" with the
// command "open", built the way the package comment tells.
func boxGroup() *cobra.Command {
	box := commandGroup(&cobra.Command{
		Use:     "box [command] [options]",
		Short:   "Work with boxes",
		Example: "  prompt-jail box open",
	})
	box.AddCommand(readOnly(&cobra.Command{
		Use:     "open [options]",
		Short:   "Open the box",
		Example: "  prompt-jail box open",
		Args:    noArguments,
		RunE:    func(cmd *cobra.Command, args []string) error { return nil },
	}))
	return box
}

func TestCommandGroupShowsItsHelpWhenRunWithoutACommand(t *testing.T) {
	help := execute([]string{"box", "--help"}, boxGroup())
	if help.exitCode != 0 || help.stderr != "" || !strings.Contains(help.stdout, "\nCommands:\n  open ") {
		t.Fatalf("box --help = %+v, want help that lists the command open", help)
	}

	for _, args := range [][]string{{"box"}, {"box", "--dry-run"}, {"help", "box"}} {
		if got := execute(args, boxGroup()); got != help {
			t.Errorf("%q = %+v, want what box --help printed: %+v", args, got, help)
		}
	}
}

func TestCommandGroupHelpNamesAHelpThatWorks(t *testing.T) {
	help := execute([]string{"box"}, boxGroup())

	hint := `Run "prompt-jail box [command] --help" for the help of one command.` + "\n"
	if !strings.HasSuffix(help.stdout, hint) {
		t.Errorf("help of box ends in %q, want %q", lastLine(help.stdout), hint)
	}
	hinted := execute([]string{"box", "open", "--help"}, boxGroup())
	if hinted.exitCode != 0 || !strings.Contains(hinted.stdout, "Open the box") {
		t.Errorf("box open --help = %+v, want the help of open", hinted)
	}
}

func TestCommandGroupRefusesAnUnknownCommand(t *testing.T) {
	got := execute([]string{"box", "opn"}, boxGroup())

	want := execution{
		stderr: `prompt-jail: unknown command "opn" (did you mean "open"?)` + "\n" +
			`Run "prompt-jail box --help" for usage.` + "\n",
		exitCode: 2,
	}
	if got != want {
		t.Errorf("box opn = %+v, want %+v", got, want)
	}
}

// A command with commands of its own that brings its own action is a command
// like any other for --dry-run: commandGroup declares nothing for it. cobra
// knows two kinds of action, RunE and Run.
func TestCommandGroupWithItsOwnActionSaysItselfWhatADryRunMeans(t *testing.T) {
	for name, withAction := range map[string]func(cmd *cobra.Command, ran *bool){
		"RunE": func(cmd *cobra.Command, ran *bool) {
			cmd.RunE = func(*cobra.Command, []string) error { *ran = true; return nil }
		},
		"Run": func(cmd *cobra.Command, ran *bool) {
			cmd.Run = func(*cobra.Command, []string) { *ran = true }
		},
	} {
		t.Run(name, func(t *testing.T) {
			var ran bool
			group := func() *cobra.Command {
				cmd := &cobra.Command{Use: "box [command] [options]"}
				withAction(cmd, &ran)
				return commandGroup(cmd)
			}

			refused := execute([]string{"box", "--dry-run"}, group())

			if ran || refused.exitCode != 1 || !strings.Contains(refused.stderr, "it was not run with --dry-run") {
				t.Errorf("box --dry-run: ran = %v, %+v; want the undeclared action refused with exit code 1", ran, refused)
			}
			if allowed := execute([]string{"box", "--dry-run"}, showsDryRun(group())); !ran || allowed != (execution{}) {
				t.Errorf("box --dry-run, declared showsDryRun: ran = %v, %+v; want the action run with exit code 0", ran, allowed)
			}
		})
	}
}

func lastLine(s string) string {
	lines := strings.SplitAfter(strings.TrimSuffix(s, "\n"), "\n")
	return lines[len(lines)-1] + "\n"
}
