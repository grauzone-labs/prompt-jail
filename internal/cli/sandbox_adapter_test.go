package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
	"github.com/grauzone-labs/prompt-jail/internal/backend/fake"
	"github.com/grauzone-labs/prompt-jail/internal/sandbox"
)

func TestUnavailableAdapterReportsThatTheRecordWasKept(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	createTestSandbox(t, dir, adapter)
	for _, command := range []string{"start", "stop", "delete"} {
		got := sandboxCLI(t, dir, nil, "yes\n", command, "demo")
		if got.exitCode != 1 || got.stdout != "" || !strings.Contains(got.stderr, "identifier") || strings.Contains(got.stderr, "[y/N]") {
			t.Errorf("%s = %+v, want a refusal before any action or prompt with record status", command, got)
		}
		if !strings.HasPrefix(got.stderr, "prompt-jail: could not "+command+` sandbox "demo":`) {
			t.Errorf("%s error lacks command context: %q", command, got.stderr)
		}
		if strings.Count(got.stderr, "sandbox-demo.json") != 1 {
			t.Errorf("want one record path in %s failure: %s", command, got.stderr)
		}
		path, retry, lookup := strings.Index(got.stderr, "sandbox-demo.json"), strings.Index(got.stderr, "Keep the record"), strings.Index(got.stderr, "Look up identifier")
		if path < 0 || retry < 0 || lookup <= path || lookup <= retry || !strings.Contains(got.stderr, "once an adapter is available") {
			t.Errorf("%s lacks retry conditions: %s", command, got.stderr)
		}
		if command == "delete" && (!strings.HasSuffix(got.stderr, ".\n") || !strings.Contains(got.stderr, "sandbox-demo.json") || !strings.Contains(got.stderr, `Check that the name label stores the sandbox name "demo".`)) {
			t.Errorf("missing guidance for an orphaned record: %q", got.stderr)
		}
		preview := sandboxCLI(t, dir, nil, "", command, "demo", "--dry-run", "--output", "json")
		var plan struct {
			Reason  string   `json:"block_reason"`
			Details []string `json:"block_details"`
		}
		if err := json.Unmarshal([]byte(preview.stdout), &plan); err != nil {
			t.Fatal(err)
		}
		advice := strings.Join(plan.Details, "\n  ")
		if !strings.Contains(advice, `on backend "podman".`+"\n  "+`Check that the name label stores the sandbox name "demo".`+"\n  If needed, ask the backend administrator") {
			t.Errorf("%s should show each lookup step on its own line: %s", command, advice)
		}
		if !strings.Contains(advice, "Look up identifier") || !strings.Contains(got.stderr, plan.Reason+"\n  "+advice) || (command == "delete" && !strings.Contains(advice, "move the record")) {
			t.Errorf("preview should give the same recovery advice for %s: %+v vs %s", command, plan, got.stderr)
		}
		if preview.exitCode != 0 || !strings.Contains(preview.stdout, `"block_reason":`) || !strings.Contains(preview.stdout, "unavailable in this build") || strings.Contains(preview.stdout, "The sandbox record remains") {
			t.Errorf("%s preview = %+v, want the unavailable adapter as a blocker", command, preview)
		}
	}
	if got := sandboxCLI(t, dir, adapter, "", "list"); got.exitCode != 0 || !strings.Contains(got.stdout, "demo") {
		t.Errorf("list = %+v, want the original sandbox record", got)
	}
}

func TestUnknownRecordedBackendDoesNotPromiseAnAdapter(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sandbox-demo.json"), []byte(`{"schema_version":1,"id":"demo-id","name":"demo","backend":"custom"}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"list"}, {"start", "demo"}, {"stop", "demo"}, {"delete", "demo"}} {
		got := sandboxCLI(t, dir, nil, "", args...)
		message := got.stdout + got.stderr
		if strings.Contains(message, "planned") || !strings.Contains(message, "custom") || !strings.Contains(message, "backend") ||
			!strings.Contains(message, "trusted backup of the sandbox record") {
			t.Errorf("%v: %s", args, message)
		}
	}
}

func TestUnavailableCreationExplainsTheRemedyInPreviewAndRefusal(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	for _, args := range [][]string{{"create", "demo", "--backend", "podman"}, {"create", "demo", "--backend", "podman", "--dry-run"}} {
		got := sandboxCLI(t, dir, nil, "", args...)
		preview := args[len(args)-1] == "--dry-run"
		message := got.stdout + got.stderr
		if (got.exitCode == 0) != preview || strings.Contains(message, "planned") || strings.Contains(message, "README") ||
			!strings.Contains(message, "unavailable in this build") || !strings.Contains(message, "build with an adapter") || strings.Contains(message, "--dry-run") {
			t.Errorf("%v: %s", args, message)
		}
	}
}

func TestInvalidRegistrationRequiresACorrectedBuildForRetry(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	createTestSandbox(t, dir, fake.New("podman"))
	for _, args := range [][]string{{"start", "demo"}, {"stop", "demo"}, {"delete", "demo"}, {"delete", "demo", "--volumes"}} {
		for _, preview := range []bool{false, true} {
			command := args
			wantExit := 1
			if preview {
				command = append(command, "--dry-run", "--output", "json")
				wantExit = 0
			}
			root := newSandboxTestRoot(dir, map[string]backend.Backend{"podman": fake.New("other")})
			got := executeOn(root, command)
			message := got.stdout + got.stderr
			if got.exitCode != wantExit || !strings.Contains(message, "corrected build") ||
				!strings.Contains(message, "both labels match") || strings.Contains(message, "once an adapter is available") {
				t.Errorf("%v: %+v", command, got)
			}
		}
	}
}

func TestMislabeledAdapterCannotActOnRecordedSandboxes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := fake.New("podman")
	createTestSandbox(t, dir, b)
	wrong := fake.New("other")
	healthy := fake.New("proxmox")
	if got := sandboxCLI(t, dir, healthy, "", "create", "healthy", "--backend", "proxmox"); got.exitCode != 0 {
		t.Fatal(got.stderr)
	}
	run := func(args ...string) execution {
		return executeOn(newSandboxTestRoot(dir, map[string]backend.Backend{"podman": wrong, "proxmox": healthy}), args)
	}
	for _, args := range [][]string{{"create", "second", "--backend", "podman"}, {"start", "demo"}, {"stop", "demo"}, {"delete", "demo"}} {
		got := run(args...)
		if got.exitCode != 1 || !strings.Contains(strings.ToLower(got.stderr), "invalid adapter registration") || strings.Contains(got.stderr, "unavailable") || strings.Contains(got.stderr, "[y/N]") {
			t.Errorf("%v: %+v", args, got)
		}
	}
	got := run("list", "--output", "json")
	if got.exitCode != 0 || !strings.Contains(got.stdout, `"status_reason":"adapter_unavailable"`) ||
		strings.Contains(got.stdout, `"status_detail"`) ||
		!strings.Contains(got.stdout, `"adapter_problem":"invalid_registration"`) ||
		!strings.Contains(got.stdout, "Invalid adapter registration") || strings.Contains(got.stdout, "second") ||
		!strings.Contains(got.stdout, `"name":"healthy"`) || !strings.Contains(got.stdout, `"status":"stopped"`) {
		t.Errorf("wrong adapter used: %+v", got)
	}
}

func TestCreateRefusesConflictingBackendDeclarations(t *testing.T) {
	b := fake.New("podman")
	enabled := backendRegistration{Declaration: b.Declaration(), Adapter: b}
	missing := backendRegistration{Declaration: b.Declaration()}
	mismatch := enabled
	mismatch.Capabilities = []backend.Capability{backend.CanShareFolders}
	for _, tc := range []struct {
		label         string
		registrations []backendRegistration
	}{
		{"duplicate with adapter first", []backendRegistration{enabled, missing}},
		{"duplicate with adapter last", []backendRegistration{missing, enabled}},
		{"duplicate without an adapter", []backendRegistration{missing, missing}},
		{"different capabilities", []backendRegistration{mismatch}},
	} {
		t.Run(tc.label, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "state")
			registry := prerequisiteRegistry{backends: tc.registrations}
			root := newRootCommandWithDependencies(registry, setupCanPrompt, func() (string, error) { return dir, nil })
			got := executeOn(root, []string{"create", "demo", "--backend", "podman"})
			if got.exitCode != 1 || !strings.Contains(strings.ToLower(got.stderr), "invalid adapter registration") || got.stdout != "" {
				t.Errorf("create with conflicting declarations = %+v", got)
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Errorf("conflicting registration touched state: %v", err)
			}
		})
	}
}

func TestTypedNilAdapterIsAnInvalidRegistration(t *testing.T) {
	var adapter *fake.Backend
	root := newSandboxTestRootWithAdapter(t.TempDir(), adapter)
	got := executeOn(root, []string{"create", "demo", "--backend", "podman"})
	if got.exitCode != 1 || !strings.Contains(strings.ToLower(got.stderr), "invalid adapter registration") {
		t.Errorf("typed nil adapter: %+v", got)
	}
}

func newSandboxTestRootWithAdapter(dir string, b backend.Backend) *cobra.Command {
	registry := prerequisiteRegistry{backends: knownBackends()}
	registry.backends[0].Adapter = b
	return newRootCommandWithDependencies(registry, setupCanPrompt, func() (string, error) { return dir, nil })
}

func TestShippedRegistrationsAndInvalidAdapterDiagnostics(t *testing.T) {
	if got := executeOn(newRootCommand(), []string{"backend", "list"}); got.exitCode != 0 || got.stderr != "" {
		t.Fatalf("invalid shipped registration: %+v", got)
	}
	for _, args := range [][]string{{"backend", "list"}, {"doctor"}, {"doctor", "--backend", "podman"}, {"setup", "--backend", "podman", "--dry-run"}} {
		root := newSandboxTestRootWithAdapter(t.TempDir(), fake.New("wrong"))
		got := executeOn(root, args)
		if got.exitCode != 1 || !strings.Contains(got.stderr, "invalid adapter registration") || got.stdout != "" {
			t.Errorf("%v ignored a broken registration: %+v", args, got)
		}
	}
	root := newSandboxTestRootWithAdapter(t.TempDir(), fake.New("wrong"))
	if got := executeOn(root, []string{"doctor", "--backend", "wslc"}); strings.Contains(got.stderr, "invalid adapter registration") {
		t.Errorf("unrelated registration blocked doctor: %+v", got)
	}
}

func TestUnknownBackendDoesNotSuggestAnImaginaryConsole(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sandbox-demo.json"), []byte("{\"schema_version\":1,\"name\":\"demo\",\"backend\":\"mystery\",\"id\":\"demo-id\"}"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"list"}, {"start", "demo"}, {"delete", "demo", "--dry-run"}} {
		got := sandboxCLI(t, dir, nil, "", args...)
		if msg := got.stdout + got.stderr; strings.Contains(msg, "mystery backend console") || !strings.Contains(msg, "prompt-jail backend list") {
			t.Errorf("unknown backend: %+v", got)
		}
	}
}

func TestMissingBackendPunctuation(t *testing.T) {
	got := execute([]string{"create", "demo"})
	line, _, _ := strings.Cut(got.stderr, "\n")
	if got.exitCode != 2 || !strings.HasSuffix(line, ".") {
		t.Errorf("usage error: %+v", got)
	}
}

func TestBusyUnrecognizedBackendRetainsLocalInformation(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := fake.New("podman")
	creating := inspectPendingCreate{Backend: b, inspect: func() {
		path := filepath.Join(dir, "sandbox-pending.json")
		original, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, bytes.Replace(original, []byte("podman"), []byte("odd"), 1), 0600); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := os.WriteFile(path, original, 0600); err != nil {
				t.Error(err)
			}
		}()
		for _, args := range [][]string{{"start", "pending"}, {"stop", "pending"}, {"delete", "pending"}, {"delete", "pending", "--volumes"}} {
			checkBusyAdapterRefusal(t, dir, sandbox.UnrecognizedBackend, args...)
		}
		plain := sandboxCLI(t, dir, nil, "", "list")
		if plain.exitCode != 0 || !strings.Contains(plain.stdout, "unrecognized backend, lock busy") {
			t.Errorf("missing reason in text: %+v", plain)
		}
		row := onlyListedSandbox(t, sandboxCLI(t, dir, nil, "", "list", "--output", "json"))
		if row.StatusReason != "adapter_unavailable" || row.StatusDetail != "busy" || row.AdapterProblem != "unrecognized_backend" {
			t.Errorf("missing backend or lock problem: %+v", row)
		}
		checkSeparateDiagnostics(t, row, "The lock is busy", "trusted backup")
		if row.ID == "" || strings.Contains(row.AdapterMessage, row.ID) {
			t.Errorf("do not suggest verifying a stale identifier: %+v", row)
		}
	}}
	if got := sandboxCLI(t, dir, creating, "", "create", "pending", "--backend", "podman"); got.exitCode != 0 {
		t.Fatal(got)
	}
}

func TestChangesReportMissingAdapterWithoutWaitingForBusyLock(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := fake.New("podman")
	creating := inspectPendingCreate{Backend: b, inspect: func() {
		for _, action := range []string{"start", "stop", "delete"} {
			checkBusyAdapterRefusal(t, dir, sandbox.MissingAdapter, action, "pending")
			preview := sandboxCLI(t, dir, b, "", action, "pending", "--dry-run", "--output", "json")
			var plan blockedChangePreview
			if preview.exitCode != 0 || json.Unmarshal([]byte(preview.stdout), &plan) != nil || plan.ID == "" ||
				!slices.Equal(plan.Codes, []string{"busy"}) || !slices.Contains(plan.Steps, sandbox.BusyIdentifierWarning) ||
				strings.Contains(strings.Join(plan.Steps, "\n"), plan.ID) {
				t.Errorf("%s should warn about the busy identifier without suggesting a lookup: %+v", action, preview)
			}
		}
	}}
	if got := sandboxCLI(t, dir, creating, "", "create", "pending", "--backend", "podman"); got.exitCode != 0 {
		t.Fatal(got)
	}
}

func TestAdapterAdviceCoversKnownProblems(t *testing.T) {
	known := sandbox.KnownAdapterProblems()
	if len(adapterHints) != len(known) {
		t.Errorf("have %d adapter hints for %d problems", len(adapterHints), len(known))
	}
	for code, hint := range adapterHints {
		if !slices.Contains(known, string(code)) || hint.label == "" || !strings.Contains(hint.retryWhen, "both labels") {
			t.Errorf("missing adapter guidance for %q", code)
		}
	}

	if !strings.Contains(adapterHints[sandbox.UnrecognizedBackend].retryWhen, "backend") ||
		!strings.Contains(adapterHints[sandbox.MissingAdapter].retryWhen, "adapter") {
		t.Error("retry conditions must identify which prerequisite to resolve")
	}
}
