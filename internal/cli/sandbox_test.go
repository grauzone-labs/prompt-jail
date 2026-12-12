package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

func newSandboxTestRoot(dir string, backends map[string]backend.Backend) *cobra.Command {
	registry := prerequisiteRegistry{backends: knownBackends()}
	for i, known := range registry.backends {
		if b := backends[known.Name]; b != nil {
			// The fake supplies its own capabilities and description. Keep the
			// key so a mislabelled adapter still exercises the registration check.
			registry.backends[i].Declaration = b.Declaration()
			registry.backends[i].Name = known.Name
			registry.backends[i].Adapter = b
		}
	}
	return newRootCommandWithDependencies(registry, setupCanPrompt, func() (string, error) { return dir, nil })
}

func sandboxCLI(t *testing.T, dir string, adapter backend.Backend, input string, args ...string) execution {
	t.Helper()
	backends := map[string]backend.Backend{}
	if adapter != nil {
		backends[adapter.Declaration().Name] = adapter
	}
	root := newSandboxTestRoot(dir, backends)
	root.SetIn(strings.NewReader(input))
	return executeOn(root, args)
}

type blockedChangePreview struct {
	Reason        string                 `json:"block_reason"`
	ID            string                 `json:"id"`
	Problem       sandbox.AdapterProblem `json:"adapter_problem"`
	Codes         []string               `json:"block_codes"`
	Steps         []string               `json:"block_details"`
	RemoveVolumes *bool                  `json:"remove_volumes"`
}

// Compare both text paths with the JSON recovery steps. The commands and
// conditions must agree even if the surrounding explanation changes.
func checkBusyAdapterRefusal(t *testing.T, dir string, problem sandbox.AdapterProblem, args ...string) {
	t.Helper()
	path := filepath.Join(dir, "sandbox-"+args[1]+".json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	run := func(flags ...string) execution {
		return sandboxCLI(t, dir, nil, "", append(slices.Clone(args), flags...)...)
	}
	refusal, preview, report := run(), run("--dry-run"), run("--dry-run", "--output", "json")
	var plan blockedChangePreview
	if report.exitCode != 0 || json.Unmarshal([]byte(report.stdout), &plan) != nil || plan.ID == "" || plan.Reason == "" || plan.Problem != problem ||
		!slices.Equal(plan.Codes, []string{"adapter_unavailable", "busy"}) {
		t.Fatalf("%v: missing blockers or identifier: %+v", args, report)
	}
	deleting, remove := args[0] == "delete", slices.Contains(args, "--volumes")
	if (plan.RemoveVolumes != nil) != deleting || (plan.RemoveVolumes != nil && *plan.RemoveVolumes != remove) {
		t.Errorf("%v: wrong volume policy: %s", args, report.stdout)
	}
	steps := strings.Join(plan.Steps, "\n  ")
	diagnostic := plan.Reason + "\n  " + steps
	if refusal.exitCode != 1 || refusal.stdout != "" || preview.exitCode != 0 ||
		!strings.Contains(refusal.stderr, diagnostic) || !strings.Contains(preview.stdout, diagnostic) {
		t.Errorf("%v: expected the same steps in previews and refusal: %+v, %+v, %+v", args, plan, preview, refusal)
	}
	warning := slices.Index(plan.Steps, sandbox.BusyIdentifierWarning)
	if warning < 0 || slices.Index(plan.Steps, refreshForLabels) <= warning || strings.Contains(steps, plan.ID) {
		t.Errorf("%v: expected a fresh listing before checking labels: %s", args, steps)
	}
	if strings.Count(steps, fmt.Sprintf("%q", path)) != 1 || slices.Contains(plan.Steps, manualRecoveryCheck) ||
		slices.Contains(plan.Steps, manualAfterBlocker) != (deleting && !remove) {
		t.Errorf("%v: unsafe record recovery: %s", args, steps)
	}
	retry := adapterHints[problem].retryWhen
	if !slices.ContainsFunc(plan.Steps, func(step string) bool {
		return strings.Contains(step, retry) && strings.Contains(step, "--volumes") == remove
	}) || (problem == sandbox.UnrecognizedBackend && !slices.Contains(plan.Steps, sandbox.UnknownBackendAdvice)) {
		t.Errorf("%v: missing retry conditions: %s", args, steps)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Errorf("%v changed a busy record: %q, %v", args, after, err)
	}
}

func TestLifecycleDoesNotRunWhenAnOptionIsSkippedOrTakesAnotherOptionAsItsValue(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	for _, args := range [][]string{
		{"create", "demo", "--backend", "--help"},
		{"create", "demo", "--backend", "--dryrun"},
		{"create", "demo", "--backend", "--dry-run"},
		{"create", "demo", "--backend", "podman", "-test.v", "--dry-run"},
		{"create", "demo", "--backend", "podman", "-test.v"},
	} {
		if result := sandboxCLI(t, dir, adapter, "", args...); result.exitCode != 2 || result.stdout != "" {
			t.Errorf("%q = %+v, want usage failure", args, result)
		}
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("refused command touched the state store: %v", err)
	}
}

func TestRunRefusesToReuseACommandTree(t *testing.T) {
	root := newRootCommand()
	if result := executeOn(root, []string{"version", "--"}); result.exitCode != 0 {
		t.Fatalf("first run = %+v", result)
	}
	if result := executeOn(root, []string{"version"}); result.exitCode != 1 || !strings.Contains(result.stderr, "already used") {
		t.Fatalf("second run = %+v, want command tree reuse failure", result)
	}
}

func createTestSandbox(t *testing.T, dir string, adapter backend.Backend) backend.ID {
	t.Helper()
	created := sandboxCLI(t, dir, adapter, "", "create", "demo", "--backend", "podman", "--output", "json")
	var result struct {
		ID backend.ID `json:"id"`
	}
	if err := json.Unmarshal([]byte(created.stdout), &result); created.exitCode != 0 || err != nil || result.ID.Validate() != nil {
		t.Fatalf("create = %+v, JSON error = %v", created, err)
	}
	return result.ID
}

func TestPreviewExplainsAnUnavailableBackendOrMissingRecord(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	for _, tc := range []struct {
		args []string
		why  string
	}{
		{[]string{"create", "demo", "--backend", "podman"}, "adapter"},
		{[]string{"start", "demo"}, "No sandbox named"},
		{[]string{"stop", "demo"}, "No sandbox named"},
		{[]string{"delete", "demo"}, "No sandbox named"},
	} {
		args := append(tc.args, "--dry-run", "--output", "json")
		got := sandboxCLI(t, dir, nil, "", args...)
		var result struct {
			DryRun      bool   `json:"dry_run"`
			BlockReason string `json:"block_reason"`
		}
		if err := json.Unmarshal([]byte(got.stdout), &result); got.exitCode != 0 || err != nil || !result.DryRun || !strings.Contains(result.BlockReason, tc.why) || !strings.HasSuffix(result.BlockReason, ".") || !startsWithCapital(result.BlockReason) {
			t.Errorf("%q = %+v, want a preview explaining %q", args, got, tc.why)
		}
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("preview touched the state directory: %v", err)
	}
}

type differentIdentity struct{ backend.Backend }

func (b differentIdentity) Status(ctx context.Context, id backend.ID) (backend.Status, error) {
	status, err := b.Backend.Status(ctx, id)
	status.Name = "private-name"
	status.ID = "private-id"
	return status, err
}

func TestPreviewChecksTheExistingRecordWithoutCallingTheBackend(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	id := createTestSandbox(t, dir, adapter)
	duplicate := sandboxCLI(t, dir, adapter, "", "create", "demo", "--backend", "podman", "--dry-run")
	if duplicate.exitCode != 0 || !strings.Contains(duplicate.stdout, `run "prompt-jail list" to check the record`) {
		t.Errorf("duplicate preview = %+v, want the existing record identified", duplicate)
	}
	doubleBlock := sandboxCLI(t, dir, nil, "", "create", "demo", "--backend", "podman", "--dry-run")
	if doubleBlock.exitCode != 0 || !strings.Contains(doubleBlock.stdout, "unavailable in this build") || !strings.Contains(doubleBlock.stdout, "already reserved") {
		t.Errorf("preview = %+v, want both blockers", doubleBlock)
	}
	refused := sandboxCLI(t, dir, nil, "", "create", "demo", "--backend", "podman")
	_, blocker, _ := strings.Cut(strings.TrimSpace(doubleBlock.stdout), "Cannot run now:\n  ")
	if refused.exitCode != 1 || refused.stdout != "" || blocker == "" || !strings.Contains(refused.stderr, blocker) {
		t.Errorf("expected both preview blockers in create error: %+v", refused)
	}
	if strings.Contains(refused.stderr, "--dry-run") {
		t.Errorf("a preview cannot resolve a name conflict: %s", refused.stderr)
	}
	mock := differentIdentity{adapter} // a status check here would report another sandbox
	deletePreview := sandboxCLI(t, dir, mock, "", "delete", "demo", "--dry-run", "--volumes")
	if deletePreview.exitCode != 0 || deletePreview.stderr != "" || !strings.Contains(deletePreview.stdout, string(id)) || strings.Contains(deletePreview.stdout, "Cannot run now") {
		t.Errorf("delete preview = %+v, want the planned action with the recorded identifier", deletePreview)
	}
	if _, present := adapter.VolumeName(id); !present {
		t.Errorf("delete preview removed the volume for %s", id)
	}
}

func TestLifecycleRedactsPrivateBackendFailures(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	createTestSandbox(t, dir, adapter)
	failing := statusFailure{adapter, errors.New("private diagnostic")}
	for _, command := range []string{"start", "stop", "delete"} {
		got := sandboxCLI(t, dir, failing, "yes\n", command, "demo")
		if got.exitCode != 1 || strings.Contains(got.stderr, "private diagnostic") || !strings.Contains(got.stderr, "no public diagnostic") {
			t.Errorf("%s = %+v, want public diagnostic only", command, got)
		}
	}
}

func TestDamagedRecordPreviewNamesTheProblem(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sandbox-bad.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	got := sandboxCLI(t, dir, nil, "", "delete", "bad", "--dry-run")
	if got.exitCode != 0 || !strings.Contains(got.stdout, "Cannot run now:\n  Damaged record:") || !strings.Contains(got.stdout, "trusted backup") || !strings.Contains(got.stdout, "no volume reference") || strings.Contains(got.stdout, "Save the name") || !strings.Contains(got.stdout, "Do not delete the original file") {
		t.Errorf("delete preview = %+v", got)
	}
}

type privateChangeFailure struct{ backend.Backend }

func (b privateChangeFailure) Start(context.Context, backend.ID, backend.SandboxName) error {
	return errors.New("private start failure")
}

func (b privateChangeFailure) Stop(context.Context, backend.ID, backend.SandboxName) error {
	return errors.New("private stop failure")
}

func (b privateChangeFailure) Delete(context.Context, backend.ID, backend.SandboxName, backend.DeleteOptions) error {
	return errors.New("private delete failure")
}

func TestChangeAndCleanupErrorsExcludePrivateAdapterDetails(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	createTestSandbox(t, dir, adapter)
	for _, command := range []string{"start", "stop", "delete"} {
		got := sandboxCLI(t, dir, privateChangeFailure{adapter}, "yes\n", command, "demo")
		if got.exitCode != 1 || strings.Contains(got.stderr, "private") || !strings.Contains(got.stderr, "no public diagnostic") {
			t.Errorf("%s = %+v, want only safe error text", command, got)
		}
		if command == "delete" && (!strings.Contains(got.stderr, "The record was kept") || !strings.Contains(got.stderr, "prompt-jail list") || !strings.Contains(got.stderr, "remaining volumes")) {
			t.Errorf("missing recovery after failed delete: %+v", got)
		}
	}
}

type requireDeadline struct{ backend.Backend }

func (b requireDeadline) Status(ctx context.Context, id backend.ID) (backend.Status, error) {
	if _, ok := ctx.Deadline(); !ok {
		return backend.Status{}, errors.New("unbounded status request")
	}
	return b.Backend.Status(ctx, id)
}

func TestLifecycleFailuresEndWithOnePeriod(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	for _, args := range [][]string{{"create", "demo", "--backend", "podman"}, {"start", "demo"}, {"stop", "demo"}, {"delete", "demo"}} {
		got := sandboxCLI(t, dir, nil, "", args...)
		if got.exitCode != 1 || !strings.HasSuffix(got.stderr, ".\n") || strings.HasSuffix(got.stderr, "..\n") {
			t.Errorf("%v: %q", args, got.stderr)
		}
	}
}

func TestDamagedRecordLabelStartsASentence(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sandbox-demo.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"start", "stop", "delete"} {
		got := sandboxCLI(t, dir, nil, "", command, "demo")
		if got.exitCode != 1 || !strings.Contains(got.stderr, "sandbox \"demo\":\n  Damaged record:") {
			t.Errorf("%s: %q", command, got.stderr)
		}
	}
}

func (b requireDeadline) Create(ctx context.Context, req backend.SandboxRequest) error {
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("unbounded create")
	}
	return b.Backend.Create(ctx, req)
}
func (b requireDeadline) Start(ctx context.Context, id backend.ID, name backend.SandboxName) error {
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("unbounded start")
	}
	return b.Backend.Start(ctx, id, name)
}
func (b requireDeadline) Stop(ctx context.Context, id backend.ID, name backend.SandboxName) error {
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("unbounded stop")
	}
	return b.Backend.Stop(ctx, id, name)
}
func (b requireDeadline) Delete(ctx context.Context, id backend.ID, expected backend.SandboxName, opts backend.DeleteOptions) error {
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("unbounded delete")
	}
	return b.Backend.Delete(ctx, id, expected, opts)
}

func TestLifecycleBoundsEachChangingBackendCall(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := requireDeadline{fake.New("podman")}
	createTestSandbox(t, dir, b)
	for _, action := range []string{"start", "stop", "delete"} {
		if got := sandboxCLI(t, dir, b, "yes\n", action, "demo"); got.exitCode != 0 {
			t.Fatalf("%s without a deadline: %+v", action, got)
		}
	}
}

func TestPreviewSeparatesBlockerAndSteps(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	createTestSandbox(t, dir, fake.New("podman"))
	for _, args := range [][]string{{"create", "demo", "--backend", "podman"}, {"delete", "demo"}} {
		got := sandboxCLI(t, dir, nil, "", append(args, "--dry-run", "--output", "json")...)
		var preview struct {
			Reason  string   `json:"block_reason"`
			Details []string `json:"block_details"`
		}
		if json.Unmarshal([]byte(got.stdout), &preview) != nil || len(preview.Details) < 2 || !startsWithCapital(preview.Reason) || len(preview.Reason) > 120 || strings.Contains(got.stdout, "skipped") {
			t.Errorf("expected short reason and steps: %+v", got)
		}
		for _, step := range preview.Details {
			if strings.HasPrefix(step, "Another blocker:") || !startsWithCapital(step) {
				t.Errorf("want a standalone detail in JSON, got %q", step)
			}
		}
		got = sandboxCLI(t, dir, nil, "", args...)
		for line := range strings.Lines(got.stderr) {
			if len(line) > 180 && !strings.Contains(line, dir) {
				t.Errorf("long error: %s", line)
			}
		}
	}
}

func TestUnrecognizedRecordHasMachineReadableProblemAndSafeRecovery(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sandbox-old.json"), []byte(`{"schema_version":1,"name":"old","backend":"mystery","id":"previous"}`), 0600); err != nil {
		t.Fatal(err)
	}
	got := sandboxCLI(t, dir, nil, "", "list", "--output", "json")
	if got.exitCode != 0 || !strings.Contains(got.stdout, `"status_reason":"adapter_unavailable"`) ||
		!strings.Contains(got.stdout, `"adapter_problem":"unrecognized_backend"`) ||
		!strings.Contains(got.stdout, `"adapter_message":`) || !strings.Contains(got.stdout, "prompt-jail backend list") ||
		strings.Contains(got.stdout, "status_message") ||
		strings.Contains(got.stdout, "status_detail") {
		t.Errorf("unrecognized backend listing: %+v", got)
	}
	message := onlyListedSandbox(t, got).AdapterMessage
	for _, detail := range []string{
		"trusted backup of the sandbox record", "backend that created the sandbox",
		"name and identifier as labels", "backend administrator to verify both labels",
		`identifier as "previous"`, `name as "old"`,
	} {
		if !strings.Contains(message, detail) {
			t.Errorf("adapter guidance missing %q: %s", detail, message)
		}
	}
	for _, args := range [][]string{{"delete", "old"}, {"delete", "old", "--dry-run"}} {
		got := sandboxCLI(t, dir, nil, "yes\n", args...)
		if !strings.Contains(got.stdout+got.stderr, "trusted backup of the sandbox record.\n  Run \"prompt-jail backend list\"") {
			t.Errorf("expected separate backend checks: %+v", got)
		}
		if msg := got.stdout + got.stderr; strings.Contains(msg, "alternative to retrying") || !strings.Contains(msg, "previous") || !strings.Contains(msg, "verify") || !strings.Contains(msg, "move the record") || strings.Count(msg, "backend administrator") != 1 || strings.Contains(msg, "mystery backend console") || strings.Contains(msg, "[y/N]") {
			t.Errorf("unknown backend recovery: %+v", got)
		}
		msg := got.stdout + got.stderr
		_, move, ok := strings.Cut(msg, "move the record")
		if !ok || !strings.Contains(move, "backend") || !strings.Contains(move, "labels") || !strings.Contains(move, "sandbox is gone") {
			t.Errorf("expected one condition for moving an unrecognized record: %s", msg)
		}
	}
}

func TestRecoveryDetailsStaySeparateAndBrief(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	createTestSandbox(t, dir, fake.New("podman"))
	if err := os.WriteFile(filepath.Join(dir, "sandbox-broken.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"broken", "demo"} {
		got := sandboxCLI(t, dir, nil, "", "delete", name, "--dry-run", "--output", "json")
		var result struct {
			Reason  string   `json:"block_reason"`
			Details []string `json:"block_details"`
		}
		const maxDetails = 8
		if json.Unmarshal([]byte(got.stdout), &result) != nil || len(result.Details) < 2 || len(result.Details) > maxDetails || len(result.Reason) > 110 {
			t.Errorf("expected a short blocker with separate steps: %+v", got)
		}
		steps := strings.Join(result.Details, " ")
		if name == "broken" && (!strings.Contains(result.Reason, "Damaged record") || !strings.Contains(steps, "trusted backup") ||
			!strings.Contains(steps, "name and identifier labels") ||
			!strings.Contains(steps, "Only if both checks pass, move the damaged record") || !strings.Contains(steps, "no volume reference")) {
			t.Errorf("missing repair instructions: %+v", got)
		}
	}
}

func TestLifecycleFailurePreservesCause(t *testing.T) {
	result := lifecycleResult{Action: "delete", Record: sandbox.Record{Name: "demo"}}
	for _, cause := range []error{context.Canceled, sandbox.MissingRecord{Name: "demo"}} {
		if err := result.failure(cause); !errors.Is(err, cause) {
			t.Errorf("%v lost cause %v", err, cause)
		}
	}
}

func TestLifecyclePreviewCodes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	check := func(action, want string, args ...string) {
		t.Helper()
		got := sandboxCLI(t, dir, nil, "", append([]string{action, "demo", "--dry-run", "--output", "json"}, args...)...)
		var preview struct {
			Codes   []string `json:"block_codes"`
			Problem string   `json:"adapter_problem"`
		}
		if got.exitCode != 0 || json.Unmarshal([]byte(got.stdout), &preview) != nil || strings.Join(preview.Codes, ",") != want {
			t.Errorf("want %s blockers %q: %+v", action, want, got)
		}
		if (preview.Problem == "missing") != strings.HasPrefix(want, "adapter_unavailable") {
			t.Errorf("wrong adapter problem for %s: %+v", action, got)
		}
	}
	check("start", "missing_record")
	check("create", "adapter_unavailable", "--backend", "podman")
	id := createTestSandbox(t, dir, fake.New("podman"))
	check("create", "adapter_unavailable,name_conflict", "--backend", "podman")
	check("stop", "adapter_unavailable")
	ref := filepath.Join(dir, "volume-reference.demo.podman."+string(id)+".json")
	if err := os.WriteFile(ref, nil, 0600); err != nil {
		t.Fatal(err)
	}
	check("delete", "adapter_unavailable,volume_reference_conflict")
	for _, args := range [][]string{{"delete", "demo"}, {"delete", "demo", "--dry-run"}, {"delete", "demo", "--dry-run", "--output", "json"}} {
		got := sandboxCLI(t, dir, nil, "", args...)
		msg := got.stdout + got.stderr
		if !strings.Contains(msg, "Verify the existing volume reference") || strings.Contains(msg, "other blocker") || strings.Contains(msg, "manual recovery") {
			t.Errorf("focus on the reference conflict before manual recovery: %+v", got)
		}
	}
	check("delete", "adapter_unavailable", "--volumes")
	if err := os.WriteFile(filepath.Join(dir, "sandbox-demo.json"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	check("stop", "damaged")
}

func TestManualRecoveryRequiresDeleteKeepingVolumes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := fake.New("podman")
	createTestSandbox(t, dir, b)
	var missing, invalid sandbox.Adapters
	missing.Register(b.Declaration(), nil)
	invalid.Register(b.Declaration(), fake.New("other"))
	keep, remove := false, true
	for _, registry := range []sandbox.Adapters{missing, invalid, {}} {
		l := sandbox.Lifecycle{Dir: dir, Adapters: registry}
		_, err := l.Target("demo")
		problem := sandbox.AdapterProblemOf(err)
		if problem == "" {
			t.Fatal("expected an adapter problem")
		}
		blocked := &sandbox.ChangeBlockers{Adapter: err, State: errors.New("reference conflict")}
		busy := errors.Join(err, sandbox.ErrBusy)
		for _, tc := range []struct {
			action                string
			volumes               *bool
			cause                 error
			manual, deferRecovery bool
		}{
			{"start", nil, err, false, false},
			{"stop", &keep, err, false, false},
			{"delete", nil, err, false, false},
			{"delete", &remove, err, false, false},
			{"delete", &remove, blocked, false, false},
			{"delete", &keep, blocked, false, true},
			{"delete", &keep, busy, false, true},
			{"delete", &keep, err, true, false},
		} {
			r := lifecycleResult{Action: tc.action, RemoveVolumes: tc.volumes}
			_, details := r.blocker(tc.cause)
			move := strings.Contains(strings.Join(details, " "), "move the record")
			if move != tc.manual || slices.Contains(details, manualRecoveryHelp) != tc.manual ||
				slices.Contains(details, manualAfterBlocker) != tc.deferRecovery {
				t.Errorf("%s %s: want manual recovery %t, deferred %t, got %v", problem, tc.action, tc.manual, tc.deferRecovery, details)
			}
		}
	}
}
