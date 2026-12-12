//go:build unix

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
)

// Signal only a subprocess. A missing handler or a forced exit must not
// stop the test runner.
func TestInterrupt(t *testing.T) {
	if scenario := os.Getenv("PROMPT_JAIL_INTERRUPT_TEST"); scenario != "" {
		os.Exit(interruptCommand(scenario))
	}
	for _, tc := range []struct {
		name string
		exit int
	}{
		{"doctor-json", 130},
		{"setup-json", 130},
		{"setup-initial-json", 130},
		{"setup-wrapped-json", 130},
		{"setup-term-json", 143},
		{"setup-text", 130},
		{"setup-after-failure-text", 130},
		{"setup-twice-text", 130},
		{"setup-term-twice-json", 143},
		{"setup-value-twice-json", 130},
		{"setup-after-recheck-json", 130},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestInterrupt$")
			cmd.Env = append(os.Environ(), "PROMPT_JAIL_INTERRUPT_TEST="+tc.name)
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != tc.exit {
				t.Fatalf("want exit %d: %v, %s %s", tc.exit, err, &stdout, &stderr)
			}
			if strings.Contains(tc.name, "twice") {
				if stdout.Len() != 0 || (strings.HasSuffix(tc.name, "json") && stderr.Len() != 0) {
					t.Errorf("second signal: %s %s", &stdout, &stderr)
				}
				if strings.HasSuffix(tc.name, "text") {
					_, warning, found := strings.Cut(stderr.String(), "prompt-jail: interrupted again.")
					if !found || strings.Count(warning, "\n") != 1 || !strings.Contains(warning, "a fix may be incomplete") ||
						!strings.Contains(warning, "Wait for any installer") || !strings.Contains(warning, "prompt-jail setup --dry-run") {
						t.Errorf("missing forced exit guidance: %s", &stderr)
					}
				}
				return
			}
			const preview = "prompt-jail setup --backend podman --dry-run"
			if strings.HasSuffix(tc.name, "text") {
				if stdout.Len() != 0 {
					t.Errorf("unexpected stdout %s", &stdout)
				}
				outcome := "Interrupted fix for second"
				if tc.name == "setup-after-failure-text" {
					outcome = "Fix failed for second"
				}
				for _, part := range []string{"Applied fix for first", outcome, "Skipped fix for third", "Settings still needs a manual fix.", "restart may be needed", "partial installation", preview} {
					if !strings.Contains(stderr.String(), part) {
						t.Errorf("missing %q: %s", part, &stderr)
					}
				}
				return
			}
			doc := requireFailure(t, execution{stdout.String(), stderr.String(), tc.exit}, "interrupted", tc.exit)
			if tc.name == "doctor-json" {
				if len(doc) != 1 {
					t.Errorf("interrupted doctor included a report: %s", &stdout)
				}
				return
			}
			if tc.name == "setup-initial-json" {
				if len(doc) != 1 || !strings.Contains(string(doc["error"]), "No fixes were applied") || !strings.Contains(string(doc["error"]), preview) {
					t.Errorf("missing assurance before approval: %s", &stdout)
				}
				return
			}
			if string(doc["shared"]) != "null" || string(doc["checks"]) != "null" {
				t.Errorf("got findings without a recheck: %s", &stdout)
			}
			if tc.name == "setup-after-recheck-json" {
				if strings.Count(string(doc["plan"]), `"outcome":"applied"`) != 3 || !strings.Contains(string(doc["error"]), preview) {
					t.Errorf("missing completed repair outcomes or next step: %s", &stdout)
				}
				return
			}
			if strings.Contains(string(doc["error"]), "context canceled") {
				t.Errorf("cancellation reported as a repair failure: %s", &stdout)
			}
			if !strings.Contains(string(doc["error"]), "restart may be needed") {
				t.Errorf("missing uncertain restart warning: %s", &stdout)
			}
			if tc.name == "setup-term-json" && !strings.Contains(string(doc["error"]), "partial installation") {
				t.Errorf("repair diagnostic missing: %s", &stdout)
			}
			var steps []struct{ Outcome string }
			if json.Unmarshal(doc["plan"], &steps) != nil || len(steps) != 3 || steps[0].Outcome != "applied" || steps[1].Outcome != "interrupted" || steps[2].Outcome != "skipped" || !strings.Contains(string(doc["error"]), preview) {
				t.Errorf("interrupted setup: %s", &stdout)
			}
		})
	}
}

func interruptCommand(scenario string) int {
	interrupt := func(ctx context.Context) error {
		sig := syscall.SIGINT
		if strings.Contains(scenario, "term") {
			sig = syscall.SIGTERM
		}
		syscall.Kill(os.Getpid(), sig)
		<-ctx.Done()
		if strings.Contains(scenario, "twice") {
			syscall.Kill(os.Getpid(), syscall.SIGINT)
			select {}
		}
		return nil // Even a repair that finishes was interrupted.
	}
	command := "setup"
	args := []string{"--backend", "podman"}
	if strings.HasPrefix(scenario, "doctor") {
		command = "doctor"
	} else {
		args = append(args, "--yes")
	}
	if strings.HasSuffix(scenario, "json") {
		args = append(args, "--output=json")
	}
	checks := prerequisiteChecks{}
	late := scenario == "setup-after-recheck-json"
	inspections := 0
	for _, name := range []string{"first", "second", "third"} {
		checks["podman"] = append(checks["podman"], backend.PrerequisiteCheck{Name: name, Run: func(ctx context.Context) (backend.PrerequisiteResult, error) {
			inspections++
			if inspections > 3 && scenario == "setup-after-failure-text" {
				// Stop during the recheck of a repair that already failed.
				if inspections == 4 {
					interrupt(ctx)
				}
				return backend.PrerequisiteResult{}, ctx.Err()
			}
			if inspections > 3 && late {
				return backend.PrerequisiteResult{Status: backend.PrerequisiteOK, Reason: "Installed."}, nil
			}
			if inspections > 3 {
				os.Exit(20)
			}
			if command == "doctor" || scenario == "setup-initial-json" {
				interrupt(ctx)
				return backend.PrerequisiteResult{}, ctx.Err()
			}
			return backend.PrerequisiteResult{Status: backend.PrerequisiteMissing, Reason: "Missing.", Fix: "Install.", Repair: &backend.PrerequisiteRepair{Source: "Example", RequiresRestart: name == "second", Apply: func(ctx context.Context) error {
				if late {
					return nil
				}
				switch name {
				case "second":
					if scenario == "setup-after-failure-text" {
						return errors.New("partial installation")
					}
					interrupt(ctx)
					if scenario == "setup-term-json" || scenario == "setup-text" {
						return errors.New("partial installation")
					}
					if scenario == "setup-wrapped-json" {
						return fmt.Errorf("install: %w", ctx.Err())
					}
					return nil
				case "third":
					os.Exit(21)
				}
				return nil
			}}}, nil
		}})
	}
	if scenario == "setup-text" || scenario == "setup-after-failure-text" {
		checks["podman"] = append(checks["podman"], checkResult("Settings", backend.PrerequisiteMissing, "Missing.", "Enable it manually."))
	}
	root := newRootCommandWithChecks(checks, prepareSetupPrompt)
	if scenario == "setup-value-twice-json" {
		// A value resembling --output cannot change the parsed output format.
		root.PersistentFlags().String("label", "", "label")
		args = append(args, "--label", "--output=text")
	}
	if late {
		// Signal between the completed action and publication of its result.
		root.PersistentPostRun = func(cmd *cobra.Command, args []string) { interrupt(cmd.Context()) }
	}
	return run(root, append([]string{command}, args...), os.Stdout, os.Stderr)
}
