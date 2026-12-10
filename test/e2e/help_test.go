package e2e

import (
	"slices"
	"strings"
	"testing"
)

func TestHelpIsShownWhenNoCommandIsGiven(t *testing.T) {
	help := promptJail(t, "--help")
	if help.exitCode != 0 || help.stderr != "" || help.stdout == "" {
		t.Fatalf("prompt-jail --help = %v, want help on stdout and exit code 0", help)
	}

	for _, args := range [][]string{{}, {"help"}, {"-h"}} {
		if got := promptJail(t, args...); got != help {
			t.Errorf("prompt-jail %q = %v, want what --help printed: %v", args, got, help)
		}
	}
}

func TestHelpExplainsTheAliasAndTheOptionsEveryCommandAccepts(t *testing.T) {
	help := promptJail(t, "--help").stdout

	for _, want := range []string{"pjail", "--dry-run", "--output format"} {
		if !strings.Contains(help, want) {
			t.Errorf("prompt-jail --help does not mention %q:\n%s", want, help)
		}
	}
}

func TestEveryCommandHasHelpWithExamples(t *testing.T) {
	for _, command := range allCommands(t) {
		t.Run(strings.Join(command, " "), func(t *testing.T) {
			help := helpOf(t, command)

			if help.exitCode != 0 || help.stderr != "" {
				t.Fatalf("--help = %v, want exit code 0 and nothing on stderr", help)
			}
			examples := section(help.stdout, "Examples:")
			if !slices.ContainsFunc(examples, func(line string) bool {
				return strings.HasPrefix(line, "  prompt-jail") || strings.HasPrefix(line, "  pjail")
			}) {
				t.Errorf("help has no example under Examples: a line that starts with two spaces and then prompt-jail or pjail:\n%s", help.stdout)
			}
			usage := section(help.stdout, "Usage:")
			if len(usage) != 1 || !strings.HasPrefix(usage[0], "  prompt-jail") || !namesTheOptions(usage[0]) {
				t.Errorf(`usage = %q, want one line that starts with prompt-jail and ends in [options], or has [options] directly before a "--"`, usage)
			}
			viaHelpCommand := promptJail(t, append([]string{"help"}, command...)...)
			if viaHelpCommand != help {
				t.Errorf("help %q = %v, want what --help printed: %v", command, viaHelpCommand, help)
			}
		})
	}
}

// namesTheOptions reports whether a usage line shows where the options go:
// at the end, or directly before the "--" of a command that passes on the
// arguments after it.
func namesTheOptions(usage string) bool {
	return strings.HasSuffix(usage, " [options]") || strings.Contains(usage, " [options] -- ")
}

func TestUsageLineNamesTheOptions(t *testing.T) {
	for usage, want := range map[string]bool{
		"  prompt-jail version [options]":                            true,
		"  prompt-jail exec <sandbox> [options] -- <command>":        true,
		"  prompt-jail version":                                      false,
		"  prompt-jail exec <sandbox> -- <command> [options] [more]": false,
	} {
		if got := namesTheOptions(usage); got != want {
			t.Errorf("namesTheOptions(%q) = %v, want %v", usage, got, want)
		}
	}
}

// allCommands returns every command of prompt-jail as its path of names, the
// program itself as the empty path first, by following the Commands sections
// of the help.
func allCommands(t *testing.T) [][]string {
	t.Helper()
	commands := [][]string{{}}
	for i := 0; i < len(commands); i++ {
		command := commands[i]
		for _, line := range section(helpOf(t, command).stdout, "Commands:") {
			name := strings.Fields(line)[0]
			commands = append(commands, append(slices.Clone(command), name))
		}
	}
	// Fail loudly if the layout of the help changed and no command is found.
	for _, want := range []string{"help", "version"} {
		if !slices.ContainsFunc(commands, func(command []string) bool { return slices.Equal(command, []string{want}) }) {
			t.Fatalf("commands found in the help = %q, want %q among them", commands, want)
		}
	}
	return commands
}

// section returns the lines of help below heading, up to the next line that
// starts at the left margin, without the blank lines.
func section(help, heading string) []string {
	_, after, found := strings.Cut("\n"+help, "\n"+heading+"\n")
	if !found {
		return nil
	}
	var lines []string
	for _, line := range strings.Split(after, "\n") {
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, " ") {
			break
		}
		lines = append(lines, line)
	}
	return lines
}

// An example may come in several blocks, and its first block need not hold a
// line that starts with the program, for example when it is a pipe.
func TestSectionOfAHelpReadsAllItsBlocks(t *testing.T) {
	help := `Add a secret.

Usage:
  prompt-jail secret add <name> [options]

Examples:
  # Add a secret from a pipe
  echo "$TOKEN" | prompt-jail secret add github

  # Add a secret and type its value
  prompt-jail secret add github

Options for every command:
      --dry-run   Show what the command would do without changing anything

Run "prompt-jail secret [command] --help" for the help of one command.
`
	for heading, want := range map[string][]string{
		"Usage:": {"  prompt-jail secret add <name> [options]"},
		"Examples:": {
			"  # Add a secret from a pipe",
			`  echo "$TOKEN" | prompt-jail secret add github`,
			"  # Add a secret and type its value",
			"  prompt-jail secret add github",
		},
		"Options for every command:": {"      --dry-run   Show what the command would do without changing anything"},
		"Commands:":                  nil,
	} {
		if got := section(help, heading); !slices.Equal(got, want) {
			t.Errorf("section %q = %q, want %q", heading, got, want)
		}
	}
}
