package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/spf13/cobra"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
)

type prerequisiteChecks map[string][]backend.PrerequisiteCheck

func newRootCommandWithChecks(checks prerequisiteChecks, preparePrompt promptPreparation) *cobra.Command {
	backends := knownBackends()
	for i := range backends {
		backends[i].Prerequisites = checks[backends[i].Name]
	}
	return newRootCommandWithPrerequisites(prerequisiteRegistry{backends: backends}, preparePrompt)
}

func TestDoctorReportsEachSelectedPrerequisite(t *testing.T) {
	checks := prerequisiteChecks{
		"podman": {{Name: "Unexpected check", Run: func(context.Context) (backend.PrerequisiteResult, error) {
			t.Fatal("doctor ran a check for a different backend")
			return backend.PrerequisiteResult{}, nil
		}}},
		"wslc": {
			checkResult("First prerequisite", backend.PrerequisiteOK, "Found.", ""),
			checkResult("Second prerequisite", backend.PrerequisiteMissing, "Missing.\n\x1b[2J", "Add it."),
			checkResult("Third prerequisite", backend.PrerequisiteOutdated, "Version 1 found.", "Update to version 2."),
		},
	}
	for _, tc := range []struct {
		format string
		stdout string
	}{
		{"text", `Prerequisite checks for wslc
First prerequisite: OK
  Reason: Found.
  Fix: No fix needed.
Second prerequisite: MISSING
  Reason: Missing.\n\x1b[2J
  Fix: Add it.
Third prerequisite: OUTDATED
  Reason: Version 1 found.
  Fix: Update to version 2.
`},
		{"json", `{"shared":[],"backends":[{"backend":"wslc","checks":[{"name":"First prerequisite","status":"ok","reason":"Found.","fix":""},{"name":"Second prerequisite","status":"missing","reason":"Missing.\n\u001b[2J","fix":"Add it."},{"name":"Third prerequisite","status":"outdated","reason":"Version 1 found.","fix":"Update to version 2."}]}]}` + "\n"},
	} {
		t.Run(tc.format, func(t *testing.T) {
			want := execution{
				stdout: tc.stdout,
			}
			for _, flag := range []string{"--dry-run=false", "--dry-run"} {
				root := newRootCommandWithChecks(checks, prepareSetupPrompt)
				if got := executeOn(root, []string{"doctor", "--backend", "wslc", "--output", tc.format, flag}); got != want {
					t.Errorf("doctor %s = %+v, want %+v", flag, got, want)
				}
			}
		})
	}
}

func checkResult(name string, status backend.PrerequisiteStatus, reason, fix string) backend.PrerequisiteCheck {
	return backend.PrerequisiteCheck{Name: name, Run: func(context.Context) (backend.PrerequisiteResult, error) {
		return backend.PrerequisiteResult{Status: status, Reason: reason, Fix: fix}, nil
	}}
}

func TestSetupOnlyAppliesAfterApproval(t *testing.T) {
	for _, tc := range []struct {
		name        string
		flags       []string
		input       string
		jsonOutput  bool
		interactive bool
		wantPrompt  bool
		wantApplied bool
		wantCode    int
	}{
		{name: "dry run also wins over yes", jsonOutput: true, flags: []string{"--dry-run", "--yes"}},
		{name: "yes with JSON", jsonOutput: true, flags: []string{"--yes"}, wantApplied: true},
		{name: "yes without a terminal", flags: []string{"--yes"}, wantApplied: true},
		{name: "interactive approval", input: "Yes\n", interactive: true, wantPrompt: true, wantApplied: true},
		{name: "interactive refusal", input: "no\n", interactive: true, wantPrompt: true, wantCode: 1},
		{name: "empty response", input: "\n", interactive: true, wantPrompt: true, wantCode: 1},
		{name: "end of input", input: "yes", interactive: true, wantPrompt: true, wantCode: 1},
		{name: "answer too long", input: strings.Repeat(" ", 4096) + "yes\n", interactive: true, wantPrompt: true, wantCode: 1},
		{name: "piped input cannot approve", input: "yes\n", wantCode: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			marker := filepath.Join(t.TempDir(), "installed")
			checks := prerequisiteChecks{"podman": {filePrerequisite("Example program", marker, func() error {
				if !tc.jsonOutput && !strings.Contains(stderr.String(), "Setup plan for podman\n\nFixes\nExample program: setup can apply this fix") {
					t.Error("the plan was not shown before the change")
				}
				if tc.wantPrompt && !strings.Contains(stderr.String(), "Apply the fixes prompt-jail can make? [y/N]") {
					t.Error("setup did not ask for confirmation before the change")
				}
				return os.WriteFile(marker, []byte("installed"), 0o600)
			})}}
			input := strings.NewReader(tc.input)
			preparePrompt := prepareSetupPrompt
			if tc.interactive {
				// These test buffers stand in for the interactive terminal.
				preparePrompt = func(in io.Reader, out io.Writer) error {
					if in != input || out != &stderr {
						t.Error("wrong prompt streams")
					}
					return nil
				}
			}
			root := newRootCommandWithChecks(checks, preparePrompt)
			root.SetIn(input)
			args := append([]string{"setup", "--backend", "podman"}, tc.flags...)
			if tc.jsonOutput {
				args = append(args, "--output=json")
			}
			if code := run(root, args, &stdout, &stderr); code != tc.wantCode {
				t.Errorf("exit code = %d, want %d\nstdout: %s\nstderr: %s", code, tc.wantCode, &stdout, &stderr)
			}
			if got := strings.Contains(stderr.String(), "Apply the fixes prompt-jail can make? [y/N]"); got != tc.wantPrompt {
				t.Errorf("prompt shown = %t, want %t; stderr: %s", got, tc.wantPrompt, &stderr)
			}
			if !tc.wantPrompt && input.Len() != len(tc.input) {
				t.Error("setup read input without prompting")
			}
			if _, err := os.Stat(marker); tc.wantApplied && err != nil || !tc.wantApplied && !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("marker stat error = %v, want change applied = %t", err, tc.wantApplied)
			}
			if tc.wantCode != 0 {
				const noTerminal = "setup needs terminal confirmation. Use --yes to apply the plan or --dry-run to preview it"
				if !tc.interactive && !tc.jsonOutput && !strings.Contains(stderr.String(), noTerminal) {
					t.Errorf("missing terminal guidance: %s", &stderr)
				}
				if stdout.Len() != 0 {
					t.Errorf("failed setup stdout = %q, want empty stdout", &stdout)
				}
				return
			}
			if !tc.jsonOutput {
				if !strings.Contains(stdout.String(), "Applied fix for Example program.") || !strings.Contains(stdout.String(), "Example program: OK") {
					t.Errorf("missing final setup results: %s", &stdout)
				}
				return
			}
			if stderr.Len() != 0 {
				t.Errorf("JSON setup stderr = %q", &stderr)
			}
			var result struct {
				Plan []struct {
					Check           string `json:"check"`
					Fix             string `json:"fix"`
					Source          string `json:"source"`
					Automatic       bool   `json:"automatic"`
					RequiresAdmin   bool   `json:"requires_admin"`
					RequiresRestart bool   `json:"requires_restart"`
					Outcome         string `json:"outcome"`
				} `json:"plan"`
				Checks          []struct{ Name, Status, Reason string } `json:"checks"`
				RestartRequired bool                                    `json:"restart_required"`
			}
			if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
				t.Fatalf("setup did not print one JSON result: %v\n%s", err, &stdout)
			}
			if len(result.Plan) != 1 {
				t.Fatalf("plan = %+v, want one step", result.Plan)
			}
			step := result.Plan[0]
			if step.Check != "Example program" || step.Fix != "Install the example program." || step.Source != "Example package source" ||
				!step.Automatic || !step.RequiresAdmin || !step.RequiresRestart {
				t.Errorf("plan step = %+v, want the example installation and its details", step)
			}
			if tc.wantApplied {
				if len(result.Checks) != 1 || result.Checks[0].Status != "ok" || result.Checks[0].Reason != "The program is installed." {
					t.Errorf("checks after setup = %+v, want the program found by a fresh check", result.Checks)
				}
				if !result.RestartRequired {
					t.Error("setup result did not report that an applied fix needs a restart")
				}
				if step.Outcome != "applied" {
					t.Errorf("plan outcome = %q, want applied", step.Outcome)
				}
			} else if result.Checks != nil || step.Outcome != "" || stderr.Len() != 0 {
				t.Errorf("dry run should only report the plan; stdout: %s, stderr: %s", &stdout, &stderr)
			}
		})
	}
}

func filePrerequisite(name, marker string, install func() error) backend.PrerequisiteCheck {
	return backend.PrerequisiteCheck{Name: name, Run: func(context.Context) (backend.PrerequisiteResult, error) {
		_, err := os.Stat(marker)
		switch {
		case err == nil:
			return backend.PrerequisiteResult{Status: backend.PrerequisiteOK, Reason: "The program is installed."}, nil
		case errors.Is(err, fs.ErrNotExist):
			return backend.PrerequisiteResult{
				Status: backend.PrerequisiteMissing,
				Reason: "The program is missing.",
				Fix:    "Install the example program.",
				Repair: &backend.PrerequisiteRepair{
					Source:          "Example package source",
					RequiresAdmin:   true,
					RequiresRestart: true,
					Apply:           func(context.Context) error { return install() },
				},
			}, nil
		default:
			return backend.PrerequisiteResult{}, err
		}
	}}
}

func TestSetupChecksAgainAfterAFixFails(t *testing.T) {
	dir := t.TempDir()
	partial, skipped := filepath.Join(dir, "partial"), filepath.Join(dir, "skipped")
	checks := prerequisiteChecks{"podman": {
		filePrerequisite("Partial fix", partial, func() error {
			if err := os.WriteFile(partial, []byte("installed"), 0o600); err != nil {
				return err
			}
			return errors.New("the installer failed after writing the file")
		}),
		filePrerequisite("Later fix", skipped, func() error {
			return os.WriteFile(skipped, []byte("installed"), 0o600)
		}),
	}}
	got := executeOn(newRootCommandWithChecks(checks, prepareSetupPrompt), []string{"setup", "--backend", "podman", "--yes"})
	if got.exitCode != 1 || !strings.Contains(got.stderr, `the fix for "Partial fix" failed: the installer failed after writing the file`) ||
		!strings.Contains(got.stderr, `run "prompt-jail setup --backend podman" again to retry available fixes`) {
		t.Errorf("setup = %+v, want the failed fix reported", got)
	}
	if got.stdout != "" {
		t.Errorf("failed setup stdout = %q, want empty stdout", got.stdout)
	}
	for _, want := range []string{"Partial fix: OK", "Later fix: MISSING", "Fix failed for Partial fix.", "Skipped fix for Later fix.", "If the failed fix changed the workstation, restart before retrying setup."} {
		if !strings.Contains(got.stderr, want) {
			t.Errorf("setup report = %q, want %q", got.stderr, want)
		}
	}
	if _, err := os.Stat(skipped); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("later fix was not skipped; stat error = %v", err)
	}
}

func TestDoctorReportsFailedChecksAlongsideOtherResults(t *testing.T) {
	backends := knownBackends()
	shared := []backend.PrerequisiteCheck{checkResult("Workstation access", backend.PrerequisiteOK, "Access is available.", "")}
	backends[0].Prerequisites = []backend.PrerequisiteCheck{
		{Name: "Unavailable detail", Run: func(context.Context) (backend.PrerequisiteResult, error) {
			return backend.PrerequisiteResult{}, errors.New("could not read the version")
		}},
		checkResult("Invalid check", backend.PrerequisiteMissing, "A piece is missing.", ""),
		filePrerequisite("Example program", filepath.Join(t.TempDir(), "installed"), func() error {
			t.Fatal("doctor applied a repair")
			return nil
		}),
	}
	backends[1].Prerequisites = []backend.PrerequisiteCheck{checkResult("Windows feature", backend.PrerequisiteOK, "The feature is available.", "")}
	for _, args := range [][]string{{"doctor"}, {"doctor", "--backend", "podman"}} {
		got := executeOn(newRootCommandWithPrerequisites(prerequisiteRegistry{backends: backends, shared: shared}, prepareSetupPrompt), args)
		if got.exitCode != 1 || got.stdout != "" || !strings.Contains(got.stderr, "could not determine the status of some prerequisites") ||
			!strings.Contains(got.stderr, `"prompt-jail setup --backend podman --dry-run"`) {
			t.Errorf("%q = %+v, want the failed checks and setup guidance", args, got)
		}
		for _, want := range []string{"Workstation access: OK", "Unavailable detail: ERROR\n  Error: could not read the version", "Invalid check: ERROR\n  Error: invalid check result: check returned no fix guidance", "Example program: MISSING"} {
			if !strings.Contains(got.stderr, want) {
				t.Errorf("%q report = %q, want %q", args, got.stderr, want)
			}
		}
		if gotWindows := strings.Contains(got.stderr, "Windows feature: OK"); gotWindows != (len(args) == 1) {
			t.Errorf("%q included the Windows feature = %v, want %v", args, gotWindows, len(args) == 1)
		}
	}
}

func TestSetupRepairsSharedPrerequisiteAndRechecksBlockedCheck(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "installed")
	shared := []backend.PrerequisiteCheck{filePrerequisite("Example program", marker, func() error {
		return os.WriteFile(marker, []byte("installed"), 0o600)
	})}
	backends := knownBackends()
	backends[0].Prerequisites = []backend.PrerequisiteCheck{{Name: "Example program", Run: func(context.Context) (backend.PrerequisiteResult, error) {
		if _, err := os.Stat(marker); err != nil {
			return backend.PrerequisiteResult{}, errors.New("the shared program is needed to check the feature")
		}
		return backend.PrerequisiteResult{Status: backend.PrerequisiteOK, Reason: "The feature is available."}, nil
	}}}
	registry := prerequisiteRegistry{backends: backends, shared: shared}
	preview := executeOn(newRootCommandWithPrerequisites(registry, prepareSetupPrompt), []string{"setup", "--backend", "podman", "--dry-run"})
	if preview.exitCode != 1 || preview.stdout != "" || !strings.Contains(preview.stderr, "\n\nChecks without a result\n") ||
		!strings.Contains(preview.stderr, "Example program (shared workstation check): setup can apply this fix") {
		t.Errorf("failed dry run = %+v, want a partial plan and error on stderr", preview)
	}
	if _, err := os.Stat(marker); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("dry run changed the workstation; stat error = %v", err)
	}
	got := executeOn(newRootCommandWithPrerequisites(registry, prepareSetupPrompt), []string{"setup", "--backend", "podman", "--yes"})
	if got.exitCode != 0 || !strings.Contains(got.stderr, "Checks without a result\nExample program: the shared program is needed") ||
		!strings.Contains(got.stderr, "Example program (shared workstation check): setup can apply this fix") {
		t.Errorf("setup = %+v, want the initial check error and the available repair in the plan", got)
	}
	for _, want := range []string{"Shared prerequisite checks\nExample program: OK", "Prerequisite checks for podman\nExample program: OK", `Restart your workstation, then run "prompt-jail doctor --backend podman" to check the result.`} {
		if !strings.Contains(got.stdout, want) {
			t.Errorf("setup results = %q, want %q", got.stdout, want)
		}
	}
}

func TestDefaultSetupBackendMatchesSupportedOperatingSystems(t *testing.T) {
	backends := knownBackends()
	defaults := map[string]string{}
	for _, registered := range backends {
		if registered.DefaultSetupOn.goos == "" {
			continue
		}
		if previous, exists := defaults[registered.DefaultSetupOn.goos]; exists {
			t.Errorf("both %s and %s default on %s", previous, registered.Name, registered.DefaultSetupOn.goos)
		}
		defaults[registered.DefaultSetupOn.goos] = registered.Name
	}
	for operatingSystem, want := range map[string]string{"linux": "podman", "windows": "wslc", "darwin": ""} {
		registered, found := defaultSetupBackend(backends, operatingSystem)
		if registered.Name != want || found != (want != "") {
			t.Errorf("default setup backend on %s = %q, found %t; want %q", operatingSystem, registered.Name, found, want)
		}
	}
}

func TestSetupRequiresBackendWhenThereIsNoDefault(t *testing.T) {
	backends := knownBackends()
	for i := range backends {
		backends[i].DefaultSetupOn = setupDefault{}
	}
	root := newRootCommandWithPrerequisites(prerequisiteRegistry{backends: backends}, prepareSetupPrompt)
	got := executeOn(root, []string{"setup"})
	if got.exitCode != 2 || got.stdout != "" || !strings.Contains(got.stderr, "--backend") ||
		!strings.Contains(got.stderr, `Run "prompt-jail setup --help" for usage.`) {
		t.Errorf("setup = %+v, want a usage error for missing --backend", got)
	}
}

func TestSetupDistinguishesSharedChecksFromAnUncheckedBackend(t *testing.T) {
	registry := prerequisiteRegistry{
		backends: knownBackends(),
		shared:   []backend.PrerequisiteCheck{checkResult("Workstation access", backend.PrerequisiteOK, "Access is available.", "")},
	}
	root := newRootCommandWithPrerequisites(registry, prepareSetupPrompt)
	got := executeOn(root, []string{"setup", "--backend", "proxmox", "--dry-run"})
	if got.exitCode != 0 || got.stderr != "" || !strings.Contains(got.stdout, "Shared workstation prerequisites are met.") ||
		!strings.Contains(got.stdout, "No checks are available for this backend.") {
		t.Errorf("shared-only setup plan = %+v, want the shared result and unavailable backend checks", got)
	}
	root = newRootCommandWithPrerequisites(registry, prepareSetupPrompt)
	got = executeOn(root, []string{"setup", "--backend", "proxmox", "--dry-run", "--output", "json"})
	if got.exitCode != 0 || got.stderr != "" || got.stdout != `{"backend":"proxmox","plan":[],"backend_checks_available":false}`+"\n" {
		t.Errorf("shared-only setup plan = %+v, want the JSON plan with backend checks marked unavailable", got)
	}
}

func TestSetupReportsAnAlreadyReadyBackendOnce(t *testing.T) {
	checks := prerequisiteChecks{"podman": {checkResult("Example program", backend.PrerequisiteOK, "Found.", "")}}
	root := newRootCommandWithChecks(checks, prepareSetupPrompt)
	got := executeOn(root, []string{"setup", "--backend", "podman"})
	if got.exitCode != 0 || got.stderr != "" || !strings.HasPrefix(got.stdout, "All prerequisites are met.\n\nPrerequisite checks for podman\n") {
		t.Errorf("setup = %+v, want the ready result on stdout without a redundant plan", got)
	}
}

func TestSetupHelpShowsDefaultsFromRegistration(t *testing.T) {
	backends := knownBackends()
	backends[0].Name = "example-backend"
	root := newRootCommandWithPrerequisites(prerequisiteRegistry{backends: backends}, prepareSetupPrompt)
	got := executeOn(root, []string{"setup", "--help"})
	if got.exitCode != 0 || !strings.Contains(got.stdout, "example-backend on Linux") || !strings.Contains(got.stdout, "wslc on Windows") {
		t.Errorf("setup help = %+v, want the registered defaults", got)
	}
}

func TestSetupReportsWhenAnAppliedFixIsWaitingForRestart(t *testing.T) {
	for _, tc := range []struct{ restart, otherUnmet bool }{{true, false}, {true, true}, {false, false}} {
		marker := filepath.Join(t.TempDir(), "enabled")
		checks := prerequisiteChecks{"wslc": {{Name: "Example feature", Run: func(context.Context) (backend.PrerequisiteResult, error) {
			// Enabling the feature writes the marker. It stays unavailable
			// until a restart, which this test never does.
			return backend.PrerequisiteResult{
				Status: backend.PrerequisiteMissing, Reason: "The feature is unavailable.", Fix: "Enable the feature.",
				Repair: &backend.PrerequisiteRepair{Source: "Example setting", RequiresRestart: tc.restart, Apply: func(context.Context) error {
					return os.WriteFile(marker, []byte("enabled"), 0o600)
				}},
			}, nil
		}}}}
		if tc.otherUnmet {
			checks["wslc"] = append(checks["wslc"], checkResult("Other feature", backend.PrerequisiteMissing, "Unavailable.", "Enable it in Settings."))
		}
		args := []string{"setup", "--backend", "wslc", "--yes"}
		if tc.restart && !tc.otherUnmet {
			args = append(args, "--output=json")
		}
		got := executeOn(newRootCommandWithChecks(checks, prepareSetupPrompt), args)
		if _, err := os.Stat(marker); err != nil {
			t.Fatalf("setup did not enable the example feature: %v", err)
		}
		if !tc.restart {
			if got.exitCode != 1 || got.stdout != "" || !strings.Contains(got.stderr, "Ran fix for Example feature. The prerequisite is still unmet.") ||
				strings.Contains(got.stderr, "Preview remaining fixes") {
				t.Errorf("setup with an ineffective fix = %+v, want the failed result on stderr", got)
			}
			continue
		}
		if tc.otherUnmet {
			if got.exitCode != 1 || got.stdout != "" || !strings.Contains(got.stderr, "Other feature: MISSING") ||
				!strings.Contains(got.stderr, "Example feature: MISSING (restart pending)") ||
				strings.Count(got.stderr, "Restart your workstation") != 1 {
				t.Errorf("setup with unrelated missing prerequisite = %+v, want the missing and pending findings on stderr", got)
			}
			continue
		}
		if got.exitCode != 0 || !strings.Contains(got.stdout, `"name":"Example feature","status":"missing"`) ||
			!strings.Contains(got.stdout, `"restart_pending":true`) || !strings.Contains(got.stdout, `"restart_required":true`) {
			t.Errorf("setup awaiting restart = %+v, want success with pending restart reported in JSON", got)
		}
	}
}

func TestSetupReportsNewFixEvenWhenTheAppliedFixRequiresRestart(t *testing.T) {
	for _, tc := range []struct {
		name   string
		fix    string
		source string
	}{
		{name: "different fix", fix: "Update the feature.", source: "Example settings"},
		{name: "different source", fix: "Enable the feature.", source: "Example package source"},
		{name: "new manual fix", fix: "Update the feature manually."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			applied := false
			check := backend.PrerequisiteCheck{Name: "Example feature", Run: func(context.Context) (backend.PrerequisiteResult, error) {
				if !applied {
					return backend.PrerequisiteResult{
						Status: backend.PrerequisiteMissing, Reason: "The feature is disabled.", Fix: "Enable the feature.",
						Repair: &backend.PrerequisiteRepair{Source: "Example settings", RequiresRestart: true, Apply: func(context.Context) error {
							applied = true
							return nil
						}},
					}, nil
				}
				result := backend.PrerequisiteResult{Status: backend.PrerequisiteOutdated, Reason: "The feature needs an update.", Fix: tc.fix}
				if tc.source != "" {
					result.Repair = &backend.PrerequisiteRepair{Source: tc.source, Apply: func(context.Context) error {
						t.Fatal("setup ran a fix that was absent from the approved plan")
						return nil
					}}
				}
				return result, nil
			}}
			checks := prerequisiteChecks{"wslc": {check}}
			got := executeOn(newRootCommandWithChecks(checks, prepareSetupPrompt), []string{"setup", "--backend", "wslc", "--yes"})
			if !applied || got.exitCode != 1 || got.stdout != "" || strings.Contains(got.stderr, "restart pending") ||
				!strings.Contains(got.stderr, "Example feature: OUTDATED\n  Reason: The feature needs an update.\n  Fix: "+tc.fix) ||
				!strings.Contains(got.stderr, "Applied fix for Example feature. The recheck found a different fix.") {
				t.Errorf("setup = %+v, want the applied fix and the new finding on stderr", got)
			}
			if strings.Count(got.stderr, "Restart your workstation") != 1 {
				t.Errorf("setup = %+v, want one restart instruction", got)
			}
			if tc.source != "" {
				_, message, _ := strings.Cut(got.stderr, "\nprompt-jail: ")
				if !strings.Contains(message, `Restart your workstation, then preview remaining fixes with "prompt-jail setup --backend wslc --dry-run"`) ||
					strings.Contains(got.stderr, `"prompt-jail doctor --backend wslc"`) {
					t.Errorf("setup = %+v, want restart followed by a preview command in the final error", got)
				}
			} else if !strings.Contains(got.stderr, `Restart your workstation, then run "prompt-jail doctor --backend wslc"`) ||
				strings.Contains(got.stderr, `"prompt-jail setup --backend wslc --dry-run"`) {
				t.Errorf("setup = %+v, want restart followed by doctor for the manual fix", got)
			}
		})
	}
}

func TestSetupReportsManualFixes(t *testing.T) {
	manual := checkResult("Workstation setting", backend.PrerequisiteMissing, "The setting is off.", "Enable it in Settings.")
	checks := prerequisiteChecks{"podman": {manual}}
	root := newRootCommandWithChecks(checks, prepareSetupPrompt)
	got := executeOn(root, []string{"setup", "--backend", "podman", "--dry-run"})
	want := execution{stdout: "Setup plan for podman\n\nFixes\nWorkstation setting: manual step\n  Fix: Enable it in Settings.\n"}
	if got != want {
		t.Errorf("setup --dry-run = %+v, want %+v", got, want)
	}
	root = newRootCommandWithChecks(checks, prepareSetupPrompt)
	got = executeOn(root, []string{"setup", "--backend", "podman"})
	if got.exitCode != 1 || strings.Count(got.stderr, "Fix: Enable it in Settings.") != 1 ||
		strings.Contains(got.stderr, "Setup plan for") || strings.Contains(got.stderr, "Apply the fixes prompt-jail can make?") || got.stdout != "" ||
		!strings.Contains(got.stderr, "No automatic fixes to apply.\n\nPrerequisite checks for podman\nWorkstation setting: MISSING") {
		t.Errorf("setup = %+v, want the manual plan and unmet result without a prompt", got)
	}
}

func TestSetupReportsAFixWhoseResultCouldNotBeChecked(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "installed")
	check := filePrerequisite("Example program", marker, func() error {
		return os.WriteFile(marker, []byte("installed"), 0o600)
	})
	inspectBeforeFix := check.Run
	check.Run = func(ctx context.Context) (backend.PrerequisiteResult, error) {
		if _, err := os.Stat(marker); err == nil {
			return backend.PrerequisiteResult{}, errors.New("unable to read the installed version")
		}
		return inspectBeforeFix(ctx)
	}
	checks := prerequisiteChecks{"podman": {check}}
	got := executeOn(newRootCommandWithChecks(checks, prepareSetupPrompt), []string{"setup", "--backend", "podman", "--yes"})
	if got.exitCode != 1 || got.stdout != "" || !strings.Contains(got.stderr, "Ran fix for Example program. The prerequisite's status could not be determined afterwards.") ||
		!strings.Contains(got.stderr, "Example program: ERROR\n  Error: unable to read the installed version") {
		t.Errorf("setup = %+v, want the attempt and inconclusive recheck on stderr", got)
	}
}

func TestSetupOffersAnotherPreviewWhenARecheckFindsANewFix(t *testing.T) {
	dir := t.TempDir()
	tool, feature := filepath.Join(dir, "tool"), filepath.Join(dir, "feature")
	installTool := filePrerequisite("Example tool", tool, func() error {
		return os.WriteFile(tool, []byte("installed"), 0o600)
	})
	checkTool := installTool.Run
	installTool.Run = func(ctx context.Context) (backend.PrerequisiteResult, error) {
		result, err := checkTool(ctx)
		if result.Repair != nil {
			result.Repair.RequiresRestart = false
		}
		return result, err
	}
	featureCheck := filePrerequisite("Example feature", feature, func() error {
		t.Fatal("setup ran a fix that was absent from the approved plan")
		return nil
	})
	checkFeature := featureCheck.Run
	featureCheck.Run = func(ctx context.Context) (backend.PrerequisiteResult, error) {
		if _, err := os.Stat(tool); err != nil {
			return backend.PrerequisiteResult{}, errors.New("the tool is needed to check the feature")
		}
		return checkFeature(ctx)
	}
	backends := knownBackends()
	backends[0].Prerequisites = []backend.PrerequisiteCheck{featureCheck}
	registry := prerequisiteRegistry{backends: backends, shared: []backend.PrerequisiteCheck{installTool}}
	got := executeOn(newRootCommandWithPrerequisites(registry, prepareSetupPrompt), []string{"setup", "--backend", "podman", "--yes"})
	_, message, _ := strings.Cut(got.stderr, "\nprompt-jail: ")
	if got.exitCode != 1 || got.stdout != "" || !strings.Contains(got.stderr, "Example feature: MISSING") ||
		strings.Contains(got.stderr, "Restart your workstation") ||
		!strings.Contains(message, `Preview remaining fixes with "prompt-jail setup --backend podman --dry-run"`) {
		t.Errorf("setup = %+v, want the newly available fix and a preview command", got)
	}
}

func TestSetupPlanEscapesAdapterText(t *testing.T) {
	checks := prerequisiteChecks{"podman": {{Name: "Example\x1b[2J", Run: func(context.Context) (backend.PrerequisiteResult, error) {
		return backend.PrerequisiteResult{
			Status: backend.PrerequisiteMissing, Reason: "The program is missing.", Fix: "Install it.\nRestart required: no",
			Repair: &backend.PrerequisiteRepair{Source: "Example source\x1b[2J\u202e", RequiresRestart: true, Apply: func(context.Context) error {
				t.Fatal("a dry run applied a fix")
				return nil
			}},
		}, nil
	}}}}
	for _, tc := range []struct {
		format string
		want   string
	}{
		{"text", `Setup plan for podman

Fixes
Example\x1b[2J: setup can apply this fix
  Fix: Install it.\nRestart required: no
  Source: Example source\x1b[2J\u202e
  Administrator rights required: no
  Restart required: yes
`},
		{"json", `{"backend":"podman","plan":[{"check":"Example\u001b[2J","fix":"Install it.\nRestart required: no","shared":false,"automatic":true,"source":"Example source\u001b[2J\u202e","requires_admin":false,"requires_restart":true}],"backend_checks_available":true}` + "\n"},
	} {
		root := newRootCommandWithChecks(checks, prepareSetupPrompt)
		got := executeOn(root, []string{"setup", "--backend", "podman", "--dry-run", "--output", tc.format})
		if got.exitCode != 0 || got.stderr != "" || got.stdout != tc.want {
			t.Errorf("setup plan in %s = %+v, want %q", tc.format, got, tc.want)
		}
	}
}

func TestSetupDoesNotApplyFixWhenPlanCannotBeShown(t *testing.T) {
	checks := prerequisiteChecks{"podman": {filePrerequisite("Example program", filepath.Join(t.TempDir(), "installed"), func() error {
		t.Fatal("setup applied the fix before showing the plan")
		return nil
	})}}
	root := newRootCommandWithChecks(checks, prepareSetupPrompt)
	var stdout bytes.Buffer
	if code := run(root, []string{"setup", "--backend", "podman", "--yes"}, &stdout, unavailableSetupOutput{}); code != 1 || stdout.Len() != 0 {
		t.Errorf("setup = (%d, %q), want exit 1 and empty stdout", code, &stdout)
	}
}

type unavailableSetupOutput struct{}

func (unavailableSetupOutput) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestSetupAcceptsAnOrdinaryWriter(t *testing.T) {
	checks := prerequisiteChecks{"podman": {checkResult("Tool", backend.PrerequisiteOK, "Present.", "")}}
	root := newRootCommandWithChecks(checks, prepareSetupPrompt)
	var stream bytes.Buffer
	setup, _, _ := root.Find([]string{"setup"})
	setup.SetOut(&stream)
	got := executeOn(root, []string{"setup", "--backend", "podman", "--dry-run"})
	if got.exitCode != 0 || !strings.Contains(stream.String(), "All prerequisites are met.") {
		t.Errorf("setup with its own writer: %+v, %s", got, &stream)
	}
}

func TestSetupHelpExplainsWhatTheUserApproves(t *testing.T) {
	got := execute([]string{"setup", "--help"})
	opening, _, _ := strings.Cut(got.stdout, "\n\n")
	for _, want := range []string{"plan", "sources", "administrator rights", "restart", "manual"} {
		if !strings.Contains(opening, want) {
			t.Errorf("setup help should explain %q in its introduction: %s", want, opening)
		}
	}
}

func TestSetupHelpPutsOptionsBeforeJSONReference(t *testing.T) {
	got := execute([]string{"setup", "--help"})
	usage, fields, found := strings.Cut(got.stdout, "JSON fields for scripts")
	beforeUsage, reference, hasUsage := strings.Cut(usage, "Usage:")
	if !strings.Contains(beforeUsage, "--dry-run") || !strings.Contains(beforeUsage, "--yes") {
		t.Error("introduce preview and approval before usage")
	}
	_, afterExamples, _ := strings.Cut(reference, "Examples:")
	examples, _, _ := strings.Cut(afterExamples, "Options:")
	for _, line := range strings.Split(examples, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "prompt-jail setup") && !strings.Contains(line, "--backend ") {
			t.Errorf("setup example relies on an operating system default: %s", line)
		}
	}
	for _, want := range []string{"discards input typed before the question", "cannot discard", "Ctrl-C", "skips later automatic fixes", "without rechecking"} {
		if !strings.Contains(afterExamples, want) {
			t.Errorf("missing setup guidance after examples: %q", want)
		}
	}
	for _, field := range []string{"backend", "plan", "check_errors", "restart_required", "shared", "checks", "outcome"} {
		if !strings.Contains(fields, `"`+field+`"`) {
			t.Errorf("missing setup report field %q in help", field)
		}
	}
	if !strings.Contains(reference, "setup cannot ask") || !strings.Contains(reference, "JSON mode was used without --dry-run or --yes") {
		t.Error("explain that setup exits 1 when it cannot ask for confirmation")
	}
	if !strings.Contains(reference, "a dry run completed without check errors") ||
		!strings.Contains(reference, "only a restart remains") {
		t.Error("explain the two successful setup modes separately")
	}
	if !strings.Contains(reference, "the plan was declined") {
		t.Error("explain that declining the plan exits with status 1")
	}
	if !hasUsage ||
		!strings.Contains(reference, "Exit codes:") || !strings.Contains(reference, "130") || !strings.Contains(reference, "143") {
		t.Errorf("want exit codes after usage: %s", got.stdout)
	}
	for _, heading := range []string{"Confirmation, failures and interrupts", "Exit codes", "JSON fields for scripts"} {
		if !strings.Contains(got.stdout, heading+":\n  ") {
			t.Errorf("want content directly under %q in setup help", heading)
		}
	}
	if got.exitCode != 0 || !found || !strings.Contains(usage, "Options for every command") ||
		!strings.Contains(fields, "backend_checks_available") {
		t.Errorf("want the JSON field reference after setup usage and options: %s", got.stdout)
	}
}

func TestHelpExplainsUnavailableChecks(t *testing.T) {
	for _, command := range []string{"doctor", "setup"} {
		args := []string{command, "--help"}
		empty := executeOn(newRootCommandWithChecks(nil, prepareSetupPrompt), args)
		const unavailable = "This version has no prerequisite checks"
		if !strings.HasSuffix(empty.stdout, "\n") {
			t.Errorf("%s help must end on a complete line", command)
		}
		_, examples, found := strings.Cut(empty.stdout, "Examples:\n")
		beforeCommand, _, _ := strings.Cut(examples, "  prompt-jail ")
		if !found || !strings.Contains(beforeCommand, "exit 1 without running checks") {
			t.Errorf("%s help must explain what to expect from the examples", command)
		}
		if command == "setup" && !strings.Contains(empty.stdout, "A second signal forces exit and may cut off the report.") {
			t.Error("explain the effect of a second signal on setup's report")
		}
		if command == "doctor" && strings.Contains(empty.stdout, "setup --backend podman --dry-run") {
			t.Error("doctor should not recommend a preview with no checks")
		}
		if empty.exitCode != 0 || !strings.Contains(empty.stdout, "This version has no prerequisite checks, so readiness is unknown.") ||
			!strings.Contains(empty.stdout, `"prompt-jail backend list"`) {
			t.Errorf("%s help should explain why readiness is unknown", command)
		}
		if !strings.Contains(empty.stdout, "readiness column") || !strings.Contains(empty.stdout, "meets each backend's prerequisites") {
			t.Errorf("%s help must explain what readiness means in backend list", command)
		}
		checks := prerequisiteChecks{"podman": {checkResult("Tool", backend.PrerequisiteOK, "Present.", "")}}
		available := executeOn(newRootCommandWithChecks(checks, prepareSetupPrompt), args)
		if !strings.HasSuffix(available.stdout, "\n") {
			t.Errorf("%s help must end on a complete line when checks are available", command)
		}
		if !strings.Contains(available.stdout, `"prompt-jail backend list"`) {
			t.Errorf("%s help must point to readiness when checks are available", command)
		}
		if available.exitCode != 0 || strings.Contains(available.stdout, unavailable) {
			t.Errorf("%s help claims no checks when a check is registered", command)
		}
	}
}

func TestUnreadableConfirmationStopsSetup(t *testing.T) {
	checks := prerequisiteChecks{"podman": {filePrerequisite("Install", filepath.Join(t.TempDir(), "missing"), func() error {
		t.Fatal("repair ran despite a read error")
		return nil
	})}}
	root := newRootCommandWithChecks(checks, func(io.Reader, io.Writer) error { return nil })
	root.SetIn(iotest.ErrReader(io.ErrClosedPipe))
	got := executeOn(root, []string{"setup", "--backend", "podman"})
	if got.exitCode != 1 || got.stdout != "" || !strings.Contains(got.stderr, "read setup confirmation: "+io.ErrClosedPipe.Error()) {
		t.Fatalf("read error: %+v", got)
	}
	if help := execute([]string{"setup", "--help"}); !strings.Contains(strings.Join(strings.Fields(help.stdout), " "), "If setup cannot read your answer, it applies no fixes.") {
		t.Error("setup help does not explain an unreadable answer")
	}
}

func TestSetupKeepsRepairsAlignedWithManualSteps(t *testing.T) {
	var ran []string
	var checks []backend.PrerequisiteCheck
	for _, name := range []string{"First", "Second"} {
		checks = append(checks, checkResult("Manual "+name, backend.PrerequisiteMissing, "Missing.", "Install it."))
		marker := filepath.Join(t.TempDir(), name)
		checks = append(checks, filePrerequisite(name, marker, func() error {
			ran = append(ran, name)
			return os.WriteFile(marker, nil, 0600)
		}))
	}
	root := newRootCommandWithChecks(prerequisiteChecks{"podman": checks}, prepareSetupPrompt)
	got := executeOn(root, []string{"setup", "--backend", "podman", "--yes", "--output=json"})
	doc := requireFailure(t, got, "prerequisites_unmet", 1)
	var steps []struct{ Check, Outcome string }
	if err := json.Unmarshal(doc["plan"], &steps); err != nil {
		t.Fatal(err)
	}
	if strings.Join(ran, ",") != "First,Second" || len(steps) != 4 {
		t.Fatalf("repairs %v, plan %v", ran, steps)
	}
	for i, name := range ran {
		manual, automatic := steps[2*i], steps[2*i+1]
		if manual.Check != "Manual "+name || manual.Outcome != "manual" || automatic.Check != name || automatic.Outcome != "applied" {
			t.Fatalf("outcomes do not match the approved plan: %v", steps)
		}
	}
}

func TestSetupHelpExplainsDiscardFailure(t *testing.T) {
	got := execute([]string{"setup", "--help"})
	_, guidance, _ := strings.Cut(got.stdout, "cannot discard pending input")
	guidance, _, _ = strings.Cut(guidance, "\n\n")
	if !strings.Contains(strings.Join(strings.Fields(guidance), " "), previewBeforeApproval) {
		t.Errorf("missing preview and approval fallback in %q", guidance)
	}
	for _, want := range []string{"cannot discard", "refuses", "--dry-run", "--yes"} {
		if !strings.Contains(got.stdout, want) {
			t.Errorf("setup help does not explain the terminal fallback: missing %q", want)
		}
	}
}

func TestSetupAssignsAnOutcomeWhenTheRepairStops(t *testing.T) {
	changes := newSetupRun("podman")
	changes.plan.Steps = []setupStep{{Automatic: true, Check: "Tool"}}
	changes.repairs = []plannedRepair{{stepIndex: 0, apply: func(context.Context) error {
		if got := changes.plan.Steps[0].Outcome; got != "" {
			t.Errorf("repair still running, already reported as %q", got)
		}
		return nil
	}}}
	var state interruptState
	ctx := context.WithValue(t.Context(), interruptStateKey{}, &state)
	apply, err := changes.track(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := apply(); err != nil {
		t.Fatal(err)
	}
	if got := changes.plan.Steps[0].Outcome; got != fixApplied {
		t.Errorf("finished repair has outcome %q", got)
	}
}

func TestHelpReferenceDoesNotDependOnDryRunRegistration(t *testing.T) {
	for _, cmd := range []*cobra.Command{{}, readOnly(&cobra.Command{})} {
		hadDeclaration := declared(cmd, readOnlyAnnotation)
		setHelpReference(cmd, "links")
		if cmd.Annotations["helpReference"] != "links" || declared(cmd, readOnlyAnnotation) != hadDeclaration {
			t.Errorf("installation help lost or changed the command declaration: %v", cmd.Annotations)
		}
	}
}

func TestPrerequisiteHelpListsExitCodes(t *testing.T) {
	for _, name := range []string{"doctor", "setup"} {
		help := execute([]string{name, "--help"})
		_, table, found := strings.Cut(help.stdout, "Exit codes:\n")
		table, _, _ = strings.Cut(table, "\n\n")
		if !strings.Contains(table, "2  the command line was not understood, and nothing ran") {
			t.Errorf("%s help must explain that nothing ran on exit 2", name)
		}
		for _, status := range []string{"0", "1", "2", "130", "143"} {
			if !found || !strings.Contains(table, " "+status+"  ") {
				t.Errorf("%s help does not list exit %s", name, status)
			}
		}
	}
}

func TestSetupApprovalNeverPromptsInJSONMode(t *testing.T) {
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	var stderr bytes.Buffer
	cmd.SetErr(&stderr)
	setup := setupCommand{options: &globalOptions{output: formatJSON}, preparePrompt: func(io.Reader, io.Writer) error {
		t.Fatal("JSON approval tried to ask a question")
		return nil
	}}
	if failure := classifyFailure(setup.approve(cmd, setupPlan{})); failure.code != codeConfirmationRequired || failure.status != 1 {
		t.Errorf("missing --yes: code %v, status %d", failure.code, failure.status)
	}
	setup.yes = true
	if err := setup.approve(cmd, setupPlan{}); err != nil || stderr.Len() != 0 {
		t.Errorf("explicit JSON approval: %v, stderr %q", err, &stderr)
	}
}

func TestHelpExplainsSharedChecksBeforeUsingThem(t *testing.T) {
	doctor := execute([]string{"doctor", "--help"}).stdout
	before, _, found := strings.Cut(doctor, "The readiness column")
	if !found || !strings.Contains(before, "Doctor runs the workstation checks") || !strings.Contains(before, "Each check reports") {
		t.Error("describe what doctor checks before explaining backend list")
	}
	setup := execute([]string{"setup", "--help"}).stdout
	if !strings.Contains(strings.Join(strings.Fields(setup), " "), "only shared workstation checks ran") {
		t.Error("explain shared workstation checks in the setup field reference")
	}
}

func TestNoChecksHelpOnlyNamesRegisteredBackends(t *testing.T) {
	b := knownBackends()[:2]
	b[0].Prerequisites = []backend.PrerequisiteCheck{checkResult("Tool", backend.PrerequisiteOK, "Installed.", "")}
	registry := prerequisiteRegistry{backends: b}
	if help, _ := registry.checkGuidance(); !strings.Contains(help, "wslc") || strings.Contains(help, "podman") || strings.Contains(help, "proxmox") {
		t.Errorf("want only the unchecked registered backend, got %q", help)
	}
	registry.shared = b[0].Prerequisites
	const sharedOnly = "Only shared workstation checks apply to wslc."
	help, notice := registry.checkGuidance()
	if note := registry.readinessNote(); note != sharedOnly || !strings.Contains(help, sharedOnly) || notice != "" {
		t.Errorf("want the backend with only shared checks in the list and help, got %q and %q", note, help)
	}
	registry.backends[1].Prerequisites = b[0].Prerequisites
	help, notice = registry.checkGuidance()
	if note := registry.readinessNote(); note != "" || help != readinessHelp || notice != "" {
		t.Errorf("every backend has its own checks, got %q and %q", note, help)
	}
}

func TestSetupRefusesUntrackedRepairs(t *testing.T) {
	other := new(interruptState)
	if err := other.trackChanges(newSetupRun("other")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		state      *interruptState
		loseReport bool
	}{
		{"no handler", nil, false},
		{"lost report", new(interruptState), true},
		{"another report", other, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changes := newSetupRun("podman")
			changes.plan.Steps = []setupStep{{Automatic: true, Check: "Tool"}}
			changes.repairs = []plannedRepair{{stepIndex: 0, apply: func(context.Context) error {
				t.Fatal("repair ran without its own interrupt report")
				return nil
			}}}
			ctx := context.WithValue(t.Context(), interruptStateKey{}, tc.state)
			apply, err := changes.track(ctx)
			if tc.loseReport {
				if err != nil {
					t.Fatal(err)
				}
				tc.state.reporter = nil
				err = apply()
			} else if apply != nil {
				t.Fatal("returned an operation despite failed registration")
			}
			failure := classifyFailure(err)
			if failure.code != codeInternal || failure.status != 1 || err == nil || !strings.Contains(err.Error(), "interrupt") || changes.applyStarted {
				t.Errorf("want internal failure before repairs, got %v, started=%t", err, changes.applyStarted)
			}
		})
	}
}
