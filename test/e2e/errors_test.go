package e2e

import (
	"os"
	"strings"
	"testing"
)

func TestCommandLineThatIsNotUnderstoodSaysWhatIsWrongAndWhereToLook(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		message string
		help    string
	}{
		{
			args:    []string{"-test.v=true", "version"},
			message: `unknown option "-test.v"`, help: "prompt-jail --help",
		}, {
			args:    []string{"version", "-test.run=x"},
			message: `unknown option "-test.run"`, help: "prompt-jail version --help",
		}, {
			args:    []string{"version", "--", "-test.run=x"},
			message: `unexpected argument "-test.run=x"`, help: "prompt-jail version --help",
		}, {
			args:    []string{"frobnicate"},
			message: `unknown command "frobnicate"`,
			help:    "prompt-jail --help",
		},
		{
			args:    []string{"versio"},
			message: `unknown command "versio" (did you mean "version"?)`,
			help:    "prompt-jail --help",
		},
		{
			args:    []string{""},
			message: `unknown command ""`,
			help:    "prompt-jail --help",
		},
		{
			// After "--" nothing is read as a command.
			args:    []string{"--", "version"},
			message: `unexpected argument "version"`,
			help:    "prompt-jail --help",
		},
		{
			// cobra would skip x and run version; checkOrder refuses that.
			args:    []string{"--", "x", "version"},
			message: `"--" cannot stand before the command "version"`,
			help:    "prompt-jail --help",
		},
		{
			// An option of prompt-jail run without a command.
			args:    []string{"--version", "version"},
			message: `option --version cannot stand before the command "version"`,
			help:    "prompt-jail --help",
		},
		{
			args:    []string{"--version", "help"},
			message: `option --version cannot stand before the command "help"`,
			help:    "prompt-jail --help",
		},
		{
			args:    []string{"version", "now"},
			message: `unexpected argument "now"`,
			help:    "prompt-jail version --help",
		},
		{
			args:    []string{"version", "--colour"},
			message: `unknown option "--colour"`,
			help:    "prompt-jail version --help",
		},
		{
			args:    []string{"version", "-x"},
			message: `unknown option "-x"`,
			help:    "prompt-jail version --help",
		},
		{
			// Several one-letter options in one word: the first is unknown.
			args:    []string{"version", "-xh"},
			message: `unknown option "-x"`,
			help:    "prompt-jail version --help",
		},
		{
			// A letter that takes more than one byte.
			args:    []string{"version", "-\u00e9"},
			message: "unknown option \"-\u00e9\"",
			help:    "prompt-jail version --help",
		},
		{
			args:    []string{"version", "--output"},
			message: "option --output needs a value",
			help:    "prompt-jail version --help",
		},
		{
			args:    []string{"--dry-run=perhaps"},
			message: `invalid value "perhaps" for option --dry-run: use "true" or "false"`,
			help:    "prompt-jail --help",
		},
		{
			args:    []string{"help", "frobnicate"},
			message: `unknown command "frobnicate"`,
			help:    "prompt-jail --help",
		},
		{
			args:    []string{"help", "version", "now"},
			message: `unexpected argument "now"`,
			help:    "prompt-jail version --help",
		},
		{
			args:    []string{"help", "help", "help"},
			message: `unexpected argument "help"`,
			help:    "prompt-jail help --help",
		},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			got := promptJail(t, tc.args...)

			want := invocation{
				stderr:   "prompt-jail: " + tc.message + "\nRun \"" + tc.help + "\" for usage.\n",
				exitCode: 2,
			}
			if got != want {
				t.Errorf("prompt-jail %q = %v, want %v", tc.args, got, want)
			}
		})
	}
}

// Every command that has commands of its own must refuse a name that is not
// one of them. This covers the root and every group found through help,
// including "backend" and "definition".
func TestEveryCommandWithCommandsRefusesAnUnknownOne(t *testing.T) {
	for _, command := range allCommands(t) {
		if len(section(helpOf(t, command).stdout, "Commands:")) == 0 {
			continue
		}
		t.Run("prompt-jail "+strings.Join(command, " "), func(t *testing.T) {
			got := promptJail(t, append(command, "frobnicate")...)

			if got.exitCode != 2 || got.stdout != "" || !strings.HasPrefix(got.stderr, `prompt-jail: unknown command "frobnicate"`) {
				t.Errorf("with the unknown command frobnicate: %v, want it refused on stderr with exit code 2; a command with commands of its own is made with commandGroup", got)
			}
		})
	}
}

// Text from the command line that comes back in an error message must not
// reach the terminal as control characters. \x1b starts an escape sequence.
func TestErrorMessageCannotSteerTheTerminal(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		message string
	}{
		{"unknown command", []string{"\x1b[2J"}, `unknown command "\x1b[2J"`},
		{"unknown option", []string{"version", "--\x1b[2J"}, `unknown option "--\x1b[2J"`},
		{"option written wrongly", []string{"version", "--=\x1b[2J"}, `invalid option "--=\x1b[2J"`},
		{"invalid value", []string{"version", "--output", "\x1b[2J"}, `invalid value "\x1b[2J" for option --output: use "text" or "json"`},
		{"unexpected argument", []string{"version", "\x1b[2J\nprompt-jail: done"}, `unexpected argument "\x1b[2J\nprompt-jail: done"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := promptJail(t, tc.args...)

			firstLine, _, _ := strings.Cut(got.stderr, "\n")
			if firstLine != "prompt-jail: "+tc.message || got.exitCode != 2 || got.stdout != "" {
				t.Errorf("prompt-jail %q = %v, want the message %q and exit code 2", tc.args, got, tc.message)
			}
			if strings.Count(got.stderr, "\n") != 2 {
				t.Errorf("stderr = %q, want two lines: the message and the help that applies", got.stderr)
			}
		})
	}
}

// cobra, the library behind the command line, answers these two names in
// every program built with it: a shell calls them to complete a command
// line. prompt-jail offers no shell completion, so they must run nothing.
func TestShellCompletionRequestsAreUnknownCommands(t *testing.T) {
	for _, args := range [][]string{
		{"__complete", "ver"},
		{"__completeNoDesc", ""},
		{"--dry-run", "__complete", "version", ""},
		{"help", "__complete"},
		{"help", "__completeNoDesc"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			got := promptJail(t, args...)

			if got.exitCode != 2 || got.stdout != "" || !strings.HasPrefix(got.stderr, `prompt-jail: unknown command "__complete`) {
				t.Errorf("prompt-jail %q = %v, want an unknown command: exit code 2 and nothing on stdout", args, got)
			}
		})
	}
}

func TestCommandThatCannotWriteItsOutputFails(t *testing.T) {
	// /dev/full is a device on Linux on which every write fails.
	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Skipf("no device on which every write fails: %v", err)
	}
	defer full.Close()

	for _, args := range [][]string{
		{"version"},
		{"version", "--output", "json"},
		{"doctor", "--bogus", "--output", "json"},
		{"--help"},
		{"help", "version"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			got := runWithStdout(t, full, releaseBuild, "prompt-jail", args...)

			if got.exitCode != 1 {
				t.Errorf("exit code = %d, want 1", got.exitCode)
			}
			if args[len(args)-1] == "json" {
				if got.stderr != "" {
					t.Errorf("JSON failure wrote stderr: %q", got.stderr)
				}
				return
			}
			if !strings.HasPrefix(got.stderr, "prompt-jail: write ") || strings.Count(got.stderr, "\n") != 1 {
				t.Errorf("stderr = %q, want one line that reports the failed write", got.stderr)
			}
		})
	}
}
