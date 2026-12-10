package e2e

import (
	"regexp"
	"strings"
	"testing"
)

// pjail is the link that build made beside the program, so this runs the
// one program under both names.
func TestBothNamesPrintTheSameVersion(t *testing.T) {
	for _, name := range []string{"prompt-jail", "pjail"} {
		t.Run(name, func(t *testing.T) {
			got := run(t, releaseBuild, name, "--version")

			want := invocation{stdout: "prompt-jail " + releaseVersion + "\n"}
			if got != want {
				t.Errorf("%s --version = %v, want %v", name, got, want)
			}
		})
	}
}

func TestBothNamesPrintTheSameVersionInABuildWithoutAReleaseVersion(t *testing.T) {
	long := run(t, plainBuild, "prompt-jail", "--version")

	short := run(t, plainBuild, "pjail", "--version")

	if short != long {
		t.Errorf("pjail --version = %v, want what prompt-jail --version printed: %v", short, long)
	}
	if !regexp.MustCompile(`^prompt-jail \S+\n$`).MatchString(long.stdout) || long.exitCode != 0 {
		t.Errorf("prompt-jail --version = %v, want one line with a version and exit code 0", long)
	}
}

func TestVersionCommandPrintsWhatTheVersionOptionPrints(t *testing.T) {
	option := promptJail(t, "--version")

	command := promptJail(t, "version")

	if command != option || command.stdout == "" {
		t.Errorf("version = %v, want what --version printed: %v", command, option)
	}
}

func TestVersionAsJSON(t *testing.T) {
	for _, args := range [][]string{
		{"version", "--output", "json"},
		{"version", "--output=json"},
		{"--output", "json", "version"},
		{"--version", "--output", "json"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			got := run(t, releaseBuild, "pjail", args...)

			want := invocation{stdout: `{"version":"` + releaseVersion + `"}` + "\n"}
			if got != want {
				t.Errorf("pjail %q = %v, want %v", args, got, want)
			}
		})
	}
}
