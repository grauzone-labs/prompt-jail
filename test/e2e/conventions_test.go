package e2e

import (
	"slices"
	"strings"
	"testing"
)

// This test shows that every command understands the two options. It adds
// --help because that is the one way to run every command, also a later one
// that changes something, without side effects; an option the command does
// not know still fails before the help is shown. It has limits: it does not
// find commands that the help hides, it does not notice a command that
// --dry-run refuses or whose own option took the place of a shared one, and
// it cannot show that a command obeys --dry-run. The tests in internal/cli
// close the gap in the middle, also for commands the help hides: they
// require every command to say what a dry run means for it and to leave the
// names of the shared options alone. A command that changes something needs
// a test of its own dry run.
func TestEveryCommandAcceptsDryRunAndJSONOutput(t *testing.T) {
	for _, command := range allCommands(t) {
		t.Run(strings.Join(command, " "), func(t *testing.T) {
			help := helpOf(t, command)

			got := promptJail(t, append(slices.Clone(command), "--dry-run", "--output", "json", "--help")...)

			if got != help || got.exitCode != 0 {
				t.Errorf("with --dry-run --output json: %v, want the options accepted and the help shown: %v", got, help)
			}
		})
	}
}

func TestDryRunOfACommandThatOnlyReadsPrintsTheSameResult(t *testing.T) {
	plain := promptJail(t, "version", "--output", "json")

	dryRun := promptJail(t, "version", "--output", "json", "--dry-run")

	if dryRun != plain || dryRun.exitCode != 0 {
		t.Errorf("version --dry-run = %v, want the result without --dry-run: %v", dryRun, plain)
	}
}

func TestUnknownOutputFormatIsRefusedWithTheValidOnes(t *testing.T) {
	got := promptJail(t, "version", "--output", "yaml")

	want := invocation{
		stderr: `prompt-jail: invalid value "yaml" for option --output: use "text" or "json"` + "\n" +
			`Run "prompt-jail version --help" for usage.` + "\n",
		exitCode: 2,
	}
	if got != want {
		t.Errorf("version --output yaml = %v, want %v", got, want)
	}
}

// The version of the hostile build stands for any text in a result that
// prompt-jail did not write itself.
func TestResultCannotSteerTheTerminal(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{
			name: "text",
			args: []string{"version"},
			want: `prompt-jail v9\x1b[31m\u202e\u0085\x7f` + "\n",
		},
		{
			name: "JSON",
			args: []string{"version", "--output", "json"},
			want: `{"version":"v9\u001b[31m\u202e\u0085\u007f"}` + "\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := run(t, hostileBuild, "prompt-jail", tc.args...)

			want := invocation{stdout: tc.want}
			if got != want {
				t.Errorf("prompt-jail %q = %v, want %v", tc.args, got, want)
			}
		})
	}
}
