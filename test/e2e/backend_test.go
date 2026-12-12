package e2e

import (
	"runtime"
	"strings"
	"testing"
)

// backendListTable is the same on every operating system.
const backendListTable = `BACKEND  DESCRIPTION                            SHARED-FOLDERS  READINESS
podman   Podman on Linux                        yes             unknown
wslc     WSL Containers on Windows 11           yes             unknown
proxmox  LXC containers on a Proxmox VE server  no              unknown

Capabilities:
  shared-folders  Can share a folder from your workstation with a sandbox.

`

// The README shows the Linux example.
const backendListText = backendListTable + `No backend is confirmed ready. This version has no prerequisite checks for podman, so "prompt-jail setup --backend podman" has nothing to check.
`

const backendListJSON = `{"backends":[` +
	`{"name":"podman","description":"Podman on Linux","capabilities":["shared-folders"],"readiness":"unknown"},` +
	`{"name":"wslc","description":"WSL Containers on Windows 11","capabilities":["shared-folders"],"readiness":"unknown"},` +
	`{"name":"proxmox","description":"LXC containers on a Proxmox VE server","capabilities":[],"readiness":"unknown"}]}` + "\n"

func TestBackendListShowsEachBackendWithItsCapabilities(t *testing.T) {
	for _, name := range []string{"prompt-jail", "pjail"} {
		t.Run(name, func(t *testing.T) {
			got := run(t, releaseBuild, name, "backend", "list")

			text := backendListText
			switch runtime.GOOS {
			case "linux":
			case "windows":
				text = backendListTable + `No backend is confirmed ready. This version has no prerequisite checks for wslc, so "prompt-jail setup --backend wslc" has nothing to check.
`
			default:
				text = backendListTable + `No backend is confirmed ready. This version has no prerequisite checks, so "prompt-jail doctor" has nothing to check.
`
			}
			want := invocation{stdout: text}
			if got != want {
				t.Errorf("%s backend list = %v, want %v", name, got, want)
			}
		})
	}
}

func TestBackendListAsJSONNamesTheCapabilitiesOfEachBackend(t *testing.T) {
	for _, args := range [][]string{
		{"backend", "list", "--output", "json"},
		{"--output=json", "backend", "list"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			got := promptJail(t, args...)

			want := invocation{stdout: backendListJSON}
			if got != want {
				t.Errorf("prompt-jail %q = %v, want %v", args, got, want)
			}
		})
	}
}

// backend list only reads, so a dry run prints the same.
func TestBackendListPrintsTheSameInADryRun(t *testing.T) {
	for _, format := range []string{"text", "json"} {
		t.Run(format, func(t *testing.T) {
			plain := promptJail(t, "backend", "list", "--output", format)

			dryRun := promptJail(t, "backend", "list", "--output", format, "--dry-run")

			if dryRun != plain || dryRun.exitCode != 0 || dryRun.stdout == "" {
				t.Errorf("backend list --dry-run = %v, want the result without --dry-run: %v", dryRun, plain)
			}
		})
	}
}

func TestBackendWithoutACommandShowsItsHelp(t *testing.T) {
	help := promptJail(t, "backend", "--help")
	if help.exitCode != 0 || help.stderr != "" || !strings.Contains(help.stdout, "\nCommands:\n  list ") {
		t.Fatalf("backend --help = %v, want help that lists the command \"list\"", help)
	}

	if got := promptJail(t, "backend"); got != help {
		t.Errorf("backend = %v, want what backend --help printed: %v", got, help)
	}
}

func TestBackendCommandLineThatIsNotUnderstoodSaysWhatIsWrong(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		message string
		help    string
	}{
		{
			args:    []string{"backend", "lst"},
			message: `unknown command "lst" (did you mean "list"?)`,
			help:    "prompt-jail backend --help",
		},
		{
			args:    []string{"backend", "list", "podman"},
			message: `unexpected argument "podman"`,
			help:    "prompt-jail backend list --help",
		},
		{
			args:    []string{"backend", "list", "--all"},
			message: `unknown option "--all"`,
			help:    "prompt-jail backend list --help",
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
