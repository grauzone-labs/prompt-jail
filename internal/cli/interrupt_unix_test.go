//go:build unix

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
)

type interruptPoint int

const (
	duringRepair interruptPoint = iota
	duringDoctor
	duringInitialCheck
	duringPrompt
	duringFailureRecheck
	afterSetup
)

type interruptScenario struct {
	name             string
	signal           syscall.Signal
	exit             int
	text             bool
	secondSignal     syscall.Signal
	point            interruptPoint
	wrapCancellation bool
	repairError      bool
	panicOnStop      bool
	flagValue        bool
}

// TestInterrupt covers graceful and forced cancellation. From the repository
// root, run the single and double Ctrl-C cases with the following command.
// go test -count=1 -v -run '^TestInterrupt$/^setup-(twice-)?text$' ./internal/cli
//
// For the manual runs in the README's "Test terminal input and Ctrl-C on Linux"
// section, the fake repair waits for keystrokes instead of signalling itself.
//
// Signal only a subprocess. A missing handler or a forced exit must not
// stop the test runner. The parent and child select the same table row.
func TestInterrupt(t *testing.T) {
	child := os.Getenv("PROMPT_JAIL_INTERRUPT_TEST")
	for _, tc := range []interruptScenario{
		{name: "doctor-twice-text", signal: syscall.SIGINT, exit: 130, point: duringDoctor, text: true, secondSignal: syscall.SIGINT},
		{name: "doctor-int-term-text", signal: syscall.SIGINT, exit: 130, point: duringDoctor, text: true, secondSignal: syscall.SIGTERM},
		{name: "doctor-term-int-text", signal: syscall.SIGTERM, exit: 143, point: duringDoctor, text: true, secondSignal: syscall.SIGINT},
		{name: "doctor-json", signal: syscall.SIGINT, exit: 130, point: duringDoctor},
		{name: "setup-panic-json", signal: syscall.SIGINT, exit: 130, panicOnStop: true},
		{name: "setup-term-panic-json", signal: syscall.SIGTERM, exit: 143, panicOnStop: true},
		{name: "setup-json", signal: syscall.SIGINT, exit: 130},
		{name: "setup-prompt-text", signal: syscall.SIGINT, exit: 130, point: duringPrompt, text: true},
		{name: "setup-initial-json", signal: syscall.SIGINT, exit: 130, point: duringInitialCheck},
		{name: "setup-wrapped-json", signal: syscall.SIGINT, exit: 130, wrapCancellation: true},
		{name: "setup-term-json", signal: syscall.SIGTERM, exit: 143, repairError: true},
		{name: "setup-text", signal: syscall.SIGINT, exit: 130, text: true, repairError: true},
		{name: "setup-after-failure-text", signal: syscall.SIGINT, exit: 130, text: true, point: duringFailureRecheck},
		{name: "setup-twice-text", signal: syscall.SIGINT, exit: 130, text: true, secondSignal: syscall.SIGINT},
		{name: "setup-term-twice-json", signal: syscall.SIGTERM, exit: 143, secondSignal: syscall.SIGINT},
		{name: "setup-value-twice-json", signal: syscall.SIGINT, exit: 130, secondSignal: syscall.SIGINT, flagValue: true},
		{name: "setup-after-recheck-json", signal: syscall.SIGINT, exit: 130, point: afterSetup},
	} {
		if child != "" {
			if child == tc.name {
				os.Exit(interruptCommand(tc, false))
			}
			if child == "manual-"+tc.name && (tc.name == "setup-text" || tc.name == "setup-twice-text") {
				os.Exit(interruptCommand(tc, true))
			}
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			cmd := interruptChild(t, tc.name)
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != tc.exit {
				t.Fatalf("want exit %d: %v, %s %s", tc.exit, err, &stdout, &stderr)
			}
			if tc.secondSignal != 0 {
				if stdout.Len() != 0 || (!tc.text && stderr.Len() != 0) {
					t.Errorf("second signal: %s %s", &stdout, &stderr)
				}
				if tc.point == duringDoctor {
					if stderr.String() != "prompt-jail: interrupted again\n" {
						t.Errorf("doctor should not give setup advice: %s", &stderr)
					}
					return
				}
				if tc.text {
					_, warning, found := strings.Cut(stderr.String(), "prompt-jail: interrupted again.")
					if !found || !strings.HasSuffix(warning, ".\n") || strings.Count(warning, "\n") != 1 || !strings.Contains(warning, "A fix may be incomplete") ||
						!strings.Contains(warning, "Wait for any installer") || !strings.Contains(warning, "prompt-jail setup --backend podman --dry-run") {
						t.Errorf("missing forced exit guidance: %s", &stderr)
					}
				}
				return
			}
			const preview = "prompt-jail setup --backend podman --dry-run"
			if tc.text {
				if stdout.Len() != 0 {
					t.Errorf("unexpected stdout %s", &stdout)
				}
				if !strings.Contains(stderr.String(), preview+"\".\n") {
					t.Errorf("expected a complete sentence for preview advice: %s", &stderr)
				}
				if tc.point == duringPrompt {
					if !strings.Contains(stderr.String(), "[y/N]") || !strings.Contains(stderr.String(), "No fixes were applied") ||
						!strings.Contains(stderr.String(), preview) {
						t.Errorf("interrupted prompt: %s", &stderr)
					}
					return
				}
				outcome := "Interrupted fix for second"
				if tc.point == duringFailureRecheck {
					outcome = "Fix failed for second"
				}
				for _, part := range []string{"Applied fix for first", outcome, "Skipped fix for third", "Settings still needs a manual fix.", "restart may be needed", `The fix for "second" reported: partial installation`, preview} {
					if !strings.Contains(stderr.String(), part) {
						t.Errorf("missing %q: %s", part, &stderr)
					}
				}
				return
			}
			doc := requireFailure(t, execution{stdout.String(), stderr.String(), tc.exit}, "interrupted", tc.exit)
			if tc.point == duringDoctor {
				if len(doc) != 1 {
					t.Errorf("interrupted doctor included a report: %s", &stdout)
				}
				return
			}
			if tc.point == duringInitialCheck {
				if len(doc) != 1 || !strings.Contains(string(doc["error"]), "No fixes were applied") || !strings.Contains(string(doc["error"]), preview) {
					t.Errorf("missing assurance before approval: %s", &stdout)
				}
				return
			}
			if string(doc["shared"]) != "null" || string(doc["checks"]) != "null" {
				t.Errorf("got findings without a recheck: %s", &stdout)
			}
			if tc.point == afterSetup {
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
			if tc.panicOnStop && (strings.Contains(stdout.String(), "sensitive repair data") || !strings.Contains(string(doc["error"]), "This is a bug")) {
				t.Errorf("missing safe panic diagnostic: %s", &stdout)
			}
			if tc.repairError && !strings.Contains(string(doc["error"]), "partial installation") {
				t.Errorf("repair diagnostic missing: %s", &stdout)
			}
			var steps []struct{ Outcome string }
			if json.Unmarshal(doc["plan"], &steps) != nil || len(steps) != 3 || steps[0].Outcome != "applied" || steps[1].Outcome != "interrupted" || steps[2].Outcome != "skipped" || !strings.Contains(string(doc["error"]), preview) {
				t.Errorf("interrupted setup: %s", &stdout)
			}
		})
	}
	// Every recognised child exits inside the loop. A typo must not turn
	// a manual check into a passing test that never ran the repair.
	if child != "" {
		t.Fatalf("unknown PROMPT_JAIL_INTERRUPT_TEST value %q. For manual checks use manual-setup-text or manual-setup-twice-text", child)
	}
}

func interruptChild(t *testing.T, name string) *exec.Cmd {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestInterrupt$")
	cmd.Env = append(os.Environ(), "PROMPT_JAIL_INTERRUPT_TEST="+name)
	return cmd
}

func interruptCommand(tc interruptScenario, manual bool) int {
	interrupt := func(ctx context.Context) error {
		if manual {
			fmt.Fprintln(os.Stderr, "Press Ctrl-C now")
		} else {
			syscall.Kill(os.Getpid(), tc.signal)
		}
		<-ctx.Done()
		if tc.secondSignal != 0 {
			if manual {
				fmt.Fprintln(os.Stderr, "\nPress Ctrl-C again")
			} else {
				syscall.Kill(os.Getpid(), tc.secondSignal)
			}
			select {}
		}
		return nil // Even a repair that finishes was interrupted.
	}
	command := "setup"
	args := []string{"--backend", "podman"}
	if tc.point == duringDoctor {
		command = "doctor"
	} else if tc.point != duringPrompt {
		args = append(args, "--yes")
	}
	if !tc.text {
		args = append(args, "--output=json")
	}
	checks := prerequisiteChecks{}
	inspections := 0
	for _, name := range []string{"first", "second", "third"} {
		checks["podman"] = append(checks["podman"], backend.PrerequisiteCheck{Name: name, Run: func(ctx context.Context) (backend.PrerequisiteResult, error) {
			inspections++
			if inspections > 3 && tc.point == duringFailureRecheck {
				// Stop during the recheck of a repair that already failed.
				if inspections == 4 {
					interrupt(ctx)
				}
				return backend.PrerequisiteResult{}, ctx.Err()
			}
			if inspections > 3 && tc.point == afterSetup {
				return backend.PrerequisiteResult{Status: backend.PrerequisiteOK, Reason: "Installed."}, nil
			}
			if inspections > 3 {
				os.Exit(20)
			}
			if tc.point == duringDoctor || tc.point == duringInitialCheck {
				interrupt(ctx)
				return backend.PrerequisiteResult{}, ctx.Err()
			}
			return backend.PrerequisiteResult{Status: backend.PrerequisiteMissing, Reason: "Missing.", Fix: "Install.", Repair: &backend.PrerequisiteRepair{Source: "Example", RequiresRestart: name == "second", Apply: func(ctx context.Context) error {
				if tc.point == afterSetup {
					return nil
				}
				switch name {
				case "second":
					if tc.point == duringFailureRecheck {
						return errors.New("partial installation")
					}
					interrupt(ctx)
					if tc.panicOnStop {
						panic("sensitive repair data")
					}
					if tc.repairError {
						return errors.New("partial installation")
					}
					if tc.wrapCancellation {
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
	if tc.text && tc.secondSignal == 0 {
		checks["podman"] = append(checks["podman"], checkResult("Settings", backend.PrerequisiteMissing, "Missing.", "Enable it manually."))
	}
	prepare := prepareSetupPrompt
	if tc.point == duringPrompt {
		prepare = func(io.Reader, io.Writer) error { return nil }
	}
	root := newRootCommandWithChecks(checks, prepare)
	if tc.point == duringPrompt {
		root.SetIn(blockedConfirmation{tc.signal})
	}
	if tc.flagValue {
		// A value resembling --output cannot change the parsed output format.
		root.PersistentFlags().String("label", "", "label")
		args = append(args, "--label", "--output=text")
	}
	if tc.point == afterSetup {
		// Signal between the completed action and publication of its result.
		root.PersistentPostRun = func(cmd *cobra.Command, args []string) { interrupt(cmd.Context()) }
	}
	return run(root, append([]string{command}, args...), os.Stdout, os.Stderr)
}

// Signal the subprocess once setup is waiting for an answer. The process
// must exit without waiting for input or starting a repair.
type blockedConfirmation struct{ signal syscall.Signal }

func (in blockedConfirmation) Read([]byte) (int, error) {
	if err := syscall.Kill(os.Getpid(), in.signal); err != nil {
		return 0, err
	}
	select {}
}
