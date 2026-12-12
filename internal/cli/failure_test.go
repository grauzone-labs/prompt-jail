package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
)

func requireFailure(t *testing.T, got execution, code string, status int) map[string]json.RawMessage {
	t.Helper()
	var doc map[string]json.RawMessage
	var problem struct {
		Code, Message string
		Details       []string
	}
	if got.exitCode != status || got.stderr != "" || json.Unmarshal([]byte(got.stdout), &doc) != nil ||
		json.Unmarshal(doc["error"], &problem) != nil || problem.Code != code || problem.Message == "" || problem.Details == nil {
		t.Fatalf("want one %s failure on stdout and exit %d, got %+v", code, status, got)
	}
	return doc
}

func TestLastOutputBeforeSeparatorFormatsEarlyErrors(t *testing.T) {
	for _, args := range [][]string{
		{"doctor", "--bogus", "--output", "json"},
		{"--output", "yaml", "doctor", "--output=json"},
		{"doctor", "--bogus", "--output=text", "--output=json", "--", "--output=text"},
	} {
		requireFailure(t, execute(args), "usage", 2)
	}
	for _, args := range [][]string{
		{"doctor", "--bogus", "--output", "yaml"},
		{"--output=json", "doctor", "--bogus", "--output", "text"},
		{"doctor", "--bogus", "--", "--output=json"},
	} {
		got := execute(args)
		if got.exitCode != 2 || got.stdout != "" || !strings.Contains(got.stderr, `unknown option "--bogus"`) {
			t.Errorf("%q: %+v", args, got)
		}
	}
}

func TestJSONFailures(t *testing.T) {
	dir := t.TempDir()
	invalid := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(invalid, []byte("["), 0600); err != nil {
		t.Fatal(err)
	}
	failed := filePrerequisite("Install", filepath.Join(dir, "absent"), func() error { return errors.New("failed") })
	var codes []string
	for _, tc := range []struct {
		code   string
		status int
		args   []string
		checks []backend.PrerequisiteCheck
		fields []string
	}{
		{"usage", 2, []string{"version", "oops"}, nil, nil},
		{"check_failed", 1, []string{"doctor"}, []backend.PrerequisiteCheck{{Name: "Broken"}}, []string{"shared", "backends"}},
		{"no_checks", 1, []string{"doctor"}, nil, nil},
		{"repair_failed", 1, []string{"setup", "--backend", "podman", "--yes"}, []backend.PrerequisiteCheck{failed}, []string{"plan", "backend", "checks", "shared", "restart_required"}},
		{"prerequisites_unmet", 1, []string{"setup", "--backend", "podman", "--yes"}, []backend.PrerequisiteCheck{checkResult("Manual", backend.PrerequisiteMissing, "Missing.", "Fix it.")}, []string{"plan", "backend", "checks", "shared", "restart_required"}},
		{"confirmation_required", 1, []string{"setup", "--backend", "podman"}, []backend.PrerequisiteCheck{failed}, nil},
		{"interrupted", 130, []string{"interrupt"}, nil, nil},
		{"cancelled", 1, []string{"decline"}, nil, nil},
		{"definition_invalid", 1, []string{"definition", "preview", invalid}, nil, nil},
		{"file_unreadable", 1, []string{"definition", "preview", filepath.Join(dir, "none")}, nil, nil},
		{"dry_run_unsupported", 1, []string{"change", "--dry-run"}, nil, nil},
		{"internal", 1, []string{"panic"}, nil, nil},
	} {
		codes = append(codes, tc.code)
		t.Run(tc.code, func(t *testing.T) {
			root := newRootCommandWithChecks(prerequisiteChecks{"podman": tc.checks}, func(io.Reader, io.Writer) bool { t.Fatal("JSON setup tried to prompt"); return true })
			// JSON setup never asks, so exercise its text refusal via a test command.
			decline := readOnly(&cobra.Command{Use: "decline", RunE: func(cmd *cobra.Command, args []string) error {
				return confirmationAnswer([]byte("no\n"), nil)
			}})
			change := &cobra.Command{Use: "change", Run: func(*cobra.Command, []string) { t.Fatal("changed in dry run") }}
			crash := readOnly(&cobra.Command{Use: "panic", Run: func(*cobra.Command, []string) { panic("fault") }})
			interrupt := readOnly(&cobra.Command{Use: "interrupt", RunE: func(*cobra.Command, []string) error { return &interruption{130} }})
			got := executeOn(root, append(tc.args, "--output=json"), decline, change, crash, interrupt)
			doc := requireFailure(t, got, tc.code, tc.status)
			for _, key := range tc.fields {
				if doc[key] == nil {
					t.Errorf("missing %s in %s", key, got.stdout)
				}
			}
		})
	}
	help := execute([]string{"--help"})
	_, section, _ := strings.Cut(help.stdout, "JSON error codes:\n")
	section, _, _ = strings.Cut(section, "\n\n")
	var listed []string
	for _, line := range strings.Split(section, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			t.Fatalf("missing code or meaning in help: %q", line)
		}
		listed = append(listed, fields[0])
	}
	slices.Sort(listed)
	slices.Sort(codes)
	if !slices.Equal(codes, listed) {
		t.Errorf("help lists %q, want %q", listed, codes)
	}
}

func TestJSONSetupRequiresExplicitApproval(t *testing.T) {
	checks := prerequisiteChecks{"podman": {{Name: "Example", Run: func(context.Context) (backend.PrerequisiteResult, error) {
		return backend.PrerequisiteResult{Status: backend.PrerequisiteMissing, Reason: "Missing.", Fix: "Install.", Repair: &backend.PrerequisiteRepair{Source: "Example", Apply: func(context.Context) error { t.Fatal("unapproved change"); return nil }}}, nil
	}}}}
	got := executeOn(newRootCommandWithChecks(checks, prepareSetupPrompt), []string{"setup", "--backend", "podman", "--output=json"})
	requireFailure(t, got, "confirmation_required", 1)
}

func TestEveryCommandReportsJSONUsageErrors(t *testing.T) {
	var visit func(*cobra.Command, []string)
	visit = func(cmd *cobra.Command, path []string) {
		args := append(slices.Clone(path), "--bogus", "--output=json")
		t.Run(cmd.CommandPath(), func(t *testing.T) { requireFailure(t, execute(args), "usage", 2) })
		for _, child := range cmd.Commands() {
			if !child.Hidden {
				visit(child, append(path, child.Name()))
			}
		}
	}
	visit(newRootCommand(), nil)
}

func TestJSONDryRunIncludesPartialPlan(t *testing.T) {
	checks := prerequisiteChecks{"podman": {{Name: "Broken"}, checkResult("Manual", backend.PrerequisiteMissing, "Missing.", "Fix it.")}}
	got := executeOn(newRootCommandWithChecks(checks, prepareSetupPrompt), []string{"setup", "--backend", "podman", "--dry-run", "--output=json"})
	doc := requireFailure(t, got, "check_failed", 1)
	if !strings.Contains(string(doc["check_errors"]), "Broken") || !strings.Contains(string(doc["plan"]), "Manual") {
		t.Errorf("missing failure or partial plan: %s", got.stdout)
	}
}
