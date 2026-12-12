//go:build unix

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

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
		{"doctor-json", 130}, {"setup-json", 130}, {"setup-term-json", 143}, {"setup-text", 130}, {"setup-twice-text", 130}, {"setup-term-twice-json", 143},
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
				if stdout.Len() != 0 || (strings.HasSuffix(tc.name, "json") && stderr.Len() != 0) ||
					(strings.HasSuffix(tc.name, "text") && !strings.HasSuffix(stderr.String(), "prompt-jail: interrupted again. Exiting immediately.\n")) {
					t.Errorf("second signal: %s %s", &stdout, &stderr)
				}
				return
			}
			const preview = "prompt-jail setup --backend podman --dry-run"
			if strings.HasSuffix(tc.name, "text") {
				if stdout.Len() != 0 {
					t.Errorf("unexpected stdout %s", &stdout)
				}
				for _, part := range []string{"Applied fix for first", "Interrupted fix for second", "Skipped fix for third", preview} {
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
	inspections := 0
	for _, name := range []string{"first", "second", "third"} {
		checks["podman"] = append(checks["podman"], backend.PrerequisiteCheck{Name: name, Run: func(ctx context.Context) (backend.PrerequisiteResult, error) {
			inspections++
			if inspections > 3 {
				os.Exit(20)
			}
			if command == "doctor" {
				interrupt(ctx)
				return backend.PrerequisiteResult{}, ctx.Err()
			}
			return backend.PrerequisiteResult{Status: backend.PrerequisiteMissing, Reason: "Missing.", Fix: "Install.", Repair: &backend.PrerequisiteRepair{Source: "Example", Apply: func(ctx context.Context) error {
				switch name {
				case "second":
					return interrupt(ctx)
				case "third":
					os.Exit(21)
				}
				return nil
			}}}, nil
		}})
	}
	return run(newRootCommandWithChecks(checks, prepareSetupPrompt), append([]string{command}, args...), os.Stdout, os.Stderr)
}
