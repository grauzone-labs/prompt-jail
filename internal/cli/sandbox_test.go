package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
	"github.com/grauzone-labs/prompt-jail/internal/backend/fake"
	"github.com/grauzone-labs/prompt-jail/internal/sandbox"
)

func TestListWithoutAStateStoreShowsNoSandboxesAndCreatesNothing(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("LOCALAPPDATA", os.Getenv("XDG_STATE_HOME"))

	got := execute([]string{"list", "--output", "json", "--dry-run"})

	want := execution{stdout: "{\"sandboxes\":[]}\n"}
	if got != want {
		t.Fatalf("list = %+v, want %+v", got, want)
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("XDG_STATE_HOME"), "prompt-jail")); !os.IsNotExist(err) {
		t.Errorf("list touched the state directory: stat returned %v", err)
	}
}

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

func TestCreateRecordsASandboxAndListReportsItStopped(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	created := sandboxCLI(t, dir, adapter, "", "create", "demo", "--backend", "podman", "--output", "json")
	if created.exitCode != 0 || created.stderr != "" {
		t.Fatalf("create = %+v", created)
	}
	var record struct {
		Name string     `json:"name"`
		ID   backend.ID `json:"id"`
	}
	if err := json.Unmarshal([]byte(created.stdout), &record); err != nil {
		t.Fatal(err)
	}
	if record.Name != "demo" || record.ID == "demo" || record.ID.Validate() != nil {
		t.Fatalf("unexpected sandbox identity: %+v", record)
	}
	listed := sandboxCLI(t, dir, adapter, "", "list", "--output", "json")
	want := fmt.Sprintf("{\"sandboxes\":[{\"name\":\"demo\",\"id\":%q,\"backend\":\"podman\",\"status\":\"stopped\"}]}\n", record.ID)
	if listed != (execution{stdout: want}) {
		t.Fatalf("list = %+v, want %s", listed, want)
	}
	status, err := adapter.Status(t.Context(), record.ID)
	if err != nil || status.Running || status.Name != "demo" || status.ID != record.ID {
		t.Fatalf("backend status after list = %+v, %v, want stopped", status, err)
	}
}

func TestStartAndStopUpdateTheObservedStatus(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	if got := sandboxCLI(t, dir, adapter, "", "create", "demo", "--backend", "podman"); got.exitCode != 0 ||
		!strings.Contains(got.stdout, `Created stopped sandbox demo`) || !strings.Contains(got.stdout, `Run "prompt-jail start demo"`) {
		t.Fatalf("create = %+v, want the stopped state and next command", got)
	}
	for _, step := range []struct{ command, status string }{{"start", "running"}, {"stop", "stopped"}} {
		for range 2 {
			got := sandboxCLI(t, dir, adapter, "", step.command, "demo")
			if got.exitCode != 0 || !strings.HasSuffix(got.stdout, " is "+step.status+".\n") {
				t.Fatalf("%s = %+v, want the final state %q", step.command, got, step.status)
			}
			listed := sandboxCLI(t, dir, adapter, "", "list", "--output", "json")
			if listed.exitCode != 0 || !strings.Contains(listed.stdout, `"status":"`+step.status+`"`) {
				t.Fatalf("list after %s = %+v, want %s", step.command, listed, step.status)
			}
		}
	}
	listed := sandboxCLI(t, dir, nil, "", "list", "--output", "json")
	if listed.exitCode != 0 || !strings.Contains(listed.stdout, `"status":"unknown"`) {
		t.Fatalf("list without an adapter = %+v, want unknown", listed)
	}
	text := sandboxCLI(t, dir, nil, "", "list")
	if text.exitCode != 0 || !strings.Contains(text.stdout, "Look up identifier") {
		t.Errorf("list without an adapter = %+v, want a hint for unknown status", text)
	}
}

func TestListExplainsUnknownStatusInJSON(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	id := createTestSandbox(t, dir, adapter)
	for _, tc := range []struct {
		adapter backend.Backend
		reason  string
		detail  string
		message string
		hint    string
	}{
		{nil, "adapter_unavailable", "", "", "Look up identifier"},
		{fake.New("podman"), "status_unverified", "not_found", "", "prompt-jail delete demo"},
		{differentIdentity{adapter}, "status_unverified", "identity_mismatch", "", "Do not delete"},
		{statusFailure{adapter, fmt.Errorf("private diagnostic: %w", os.ErrPermission)}, "status_unverified", "backend_error", "permission denied", "permission denied"},
		{statusFailure{adapter, context.DeadlineExceeded}, "status_unverified", "check_timeout", "The status check timed out.", "responding"},
		{statusFailure{adapter, errors.New("private diagnostic")}, "status_unverified", "backend_error", "no public diagnostic available", "backend logs"},
		{statusFailure{adapter, safeDiagnostic{}}, "status_unverified", "backend_error", "service offline\nretry.", `service offline\nretry.`},
	} {
		got := sandboxCLI(t, dir, tc.adapter, "", "list", "--output", "json")
		detail := ""
		if tc.detail != "" {
			detail = fmt.Sprintf(`,"status_detail":%q`, tc.detail)
		}
		if tc.message != "" {
			detail += fmt.Sprintf(`,"status_message":%q`, tc.message)
		}
		if tc.adapter == nil {
			detail += `,"adapter_problem":"missing"`
		}
		want := fmt.Sprintf(`{"sandboxes":[{"name":"demo","id":%q,"backend":"podman","status":"unknown","status_reason":%q%s}]}`+"\n", id, tc.reason, detail)
		if got != (execution{stdout: want}) {
			t.Errorf("list = %+v, want %s", got, want)
		}
		plain := sandboxCLI(t, dir, tc.adapter, "", "list")
		if (tc.detail == "backend_error" || tc.detail == "check_timeout") && (!strings.HasSuffix(plain.stdout, ".\n") || !strings.Contains(plain.stdout, `"prompt-jail list"`)) {
			t.Errorf("missing next step or punctuation: %q", plain.stdout)
		}
		if tc.detail == "identity_mismatch" && !strings.Contains(plain.stdout, "trusted backup") {
			t.Errorf("missing recovery guidance for a mismatched record: %q", plain.stdout)
		}
		if tc.message == (safeDiagnostic{}).PublicMessage() && (strings.Contains(plain.stdout, "retry..") || strings.Contains(plain.stdout, "backend logs")) {
			t.Errorf("want the public diagnostic without extra punctuation or fallback advice: %q", plain.stdout)
		}
		if plain.exitCode != 0 || !strings.Contains(plain.stdout, tc.hint) || strings.Contains(plain.stdout, "private diagnostic") {
			t.Errorf("list for %s = %+v, want %q", tc.reason, plain, tc.hint)
		}
	}
}

type statusFailure struct {
	backend.Backend
	err error
}

func (b statusFailure) Status(context.Context, backend.ID) (backend.Status, error) {
	return backend.Status{}, b.err
}

type safeDiagnostic struct{}

func (safeDiagnostic) Error() string         { return "private diagnostic" }
func (safeDiagnostic) PublicMessage() string { return "service offline\nretry." }

type unverifiedNetwork struct{ backend.Backend }

func (b unverifiedNetwork) Status(ctx context.Context, id backend.ID) (backend.Status, error) {
	status, err := b.Backend.Status(ctx, id)
	if status.Running {
		status.Network = backend.Network{}
	}
	return status, err
}

func TestStartStopsASandboxWhoseNetworkFailsVerification(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	created := sandboxCLI(t, dir, adapter, "", "create", "demo", "--backend", "podman")
	if created.exitCode != 0 {
		t.Fatalf("create = %+v", created)
	}
	started := sandboxCLI(t, dir, unverifiedNetwork{adapter}, "", "start", "demo")
	if started.exitCode != 1 || !strings.Contains(started.stderr, "the sandbox is stopped: the network check failed for sandbox") || !strings.Contains(started.stderr, "Check the backend's network setup.") {
		t.Fatalf("start = %+v, want stop outcome followed by the network check failure and guidance", started)
	}
	listed := sandboxCLI(t, dir, adapter, "", "list", "--output", "json")
	if listed.exitCode != 0 || !strings.Contains(listed.stdout, `"status":"stopped"`) {
		t.Fatalf("list after failed verification = %+v, want stopped", listed)
	}
}

type refusingStart struct{ backend.Backend }

func (refusingStart) Start(context.Context, backend.ID, backend.SandboxName) error {
	return errors.New("the backend refused to start the sandbox")
}

func TestStartFailureReportsTheStoppedStateAndRetryCommand(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	id := createTestSandbox(t, dir, adapter)
	got := sandboxCLI(t, dir, refusingStart{adapter}, "", "start", "demo")
	if got.exitCode != 1 || got.stdout != "" || !strings.Contains(got.stderr, `could not start sandbox "demo": the sandbox is stopped`) || !strings.Contains(got.stderr, `run "prompt-jail start demo" to retry`) {
		t.Errorf("start = %+v, want the stopped state and retry command", got)
	}
	if status, err := adapter.Status(t.Context(), id); err != nil || status.Running {
		t.Errorf("backend status = %+v, %v, want stopped", status, err)
	}
}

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
		if command != "delete" && (!strings.Contains(got.stderr, "Keep the record") || !strings.Contains(got.stderr, "once an adapter is available")) {
			t.Errorf("%s lacks retry conditions: %s", command, got.stderr)
		}
		if command == "delete" && (!strings.HasSuffix(got.stderr, ".\n") || !strings.Contains(got.stderr, "sandbox-demo.json") || !strings.Contains(got.stderr, "verify")) {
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

func TestDeleteReportsFinalStateWhenTheBackendAlreadyRemovedTheSandbox(t *testing.T) {
	for _, tc := range []struct {
		args   []string
		volume string
	}{
		{[]string{"delete", "demo"}, "The sandbox and its volumes are absent from the backend"},
		{[]string{"delete", "demo", "--volumes"}, "The sandbox and its volumes are absent from the backend"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "state")
			adapter := fake.New("podman")
			id := createTestSandbox(t, dir, adapter)
			if err := adapter.Delete(t.Context(), id, "demo", backend.DeleteOptions{RemoveVolumes: true}); err != nil {
				t.Fatal(err)
			}
			got := sandboxCLI(t, dir, adapter, "yes\n", tc.args...)
			identifier := "identifier " + string(id)
			if got.exitCode != 0 || !strings.Contains(got.stdout, "Removed the record for sandbox demo") || !strings.Contains(got.stdout, tc.volume) || !strings.Contains(got.stdout, identifier) || !strings.Contains(got.stderr, identifier) {
				t.Errorf("delete = %+v, want the removed record and volume outcome", got)
			}
			if got := sandboxCLI(t, dir, adapter, "", "list", "--output", "json"); got != (execution{stdout: "{\"sandboxes\":[]}\n"}) {
				t.Errorf("list = %+v, want an empty store", got)
			}
		})
	}
}

func TestDeleteRequiresConfirmationAndRemovesTheRecord(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	if got := sandboxCLI(t, dir, adapter, "", "create", "demo", "--backend", "podman"); got.exitCode != 0 {
		t.Fatalf("create = %+v", got)
	}
	for _, answer := range []string{"", "no\n"} {
		refused := sandboxCLI(t, dir, adapter, answer, "delete", "demo")
		if refused.exitCode != 1 || !strings.Contains(refused.stderr, "[y/N]") || refused.stdout != "" {
			t.Fatalf("delete with %q = %+v, want confirmation and failure", answer, refused)
		}
		if listed := sandboxCLI(t, dir, adapter, "", "list"); !strings.Contains(listed.stdout, "demo") {
			t.Fatalf("list after cancellation = %+v, want demo", listed)
		}
	}
	deleted := sandboxCLI(t, dir, adapter, "YES\n", "delete", "demo", "--output", "json")
	if deleted.exitCode != 0 || !strings.Contains(deleted.stdout, `"sandbox_deleted":true`) || !strings.Contains(deleted.stdout, `"remove_volumes":false`) || !strings.Contains(deleted.stderr, "[y/N]") {
		t.Fatalf("delete = %+v, want confirmed deletion keeping volumes", deleted)
	}
	if got := sandboxCLI(t, dir, adapter, "", "list", "--output", "json"); got != (execution{stdout: "{\"sandboxes\":[]}\n"}) {
		t.Fatalf("list after deletion = %+v, want no sandboxes", got)
	}
}

func TestCreateReportsTheBackendOptionWhenItConsumedAnotherOption(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	for _, option := range [][]string{{"--output", "json"}, {"--dry-run"}, {"--help"}} {
		args := append([]string{"create", "demo", "--backend"}, option...)
		got := sandboxCLI(t, dir, adapter, "", args...)
		want := fmt.Sprintf("option --backend needs a backend name, got %q", option[0])
		if got.exitCode != 2 || got.stdout != "" || !strings.Contains(got.stderr, want) {
			t.Errorf("%q = %+v, want the invalid --backend value diagnostic", args, got)
		}
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("refused create touched the state store: %v", err)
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

func TestMainWithNilArgumentsShowsHelpWithoutReadingProcessArguments(t *testing.T) {
	original := os.Args
	t.Cleanup(func() { os.Args = original })
	os.Args = []string{original[0], "version"}
	var stdout, stderr bytes.Buffer
	if code := Main(nil, &stdout, &stderr); code != 0 || stderr.Len() != 0 || !strings.Contains(stdout.String(), "Usage:") {
		t.Fatalf("Main(nil) = %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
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

func TestDeleteKeepsVolumesUnlessAskedToRemoveThem(t *testing.T) {
	for _, remove := range []bool{false, true} {
		t.Run(fmt.Sprintf("remove volumes %t", remove), func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "state")
			adapter := fake.New("podman")
			id := createTestSandbox(t, dir, adapter)
			if name, exists := adapter.VolumeName(id); !exists || name != "demo" {
				t.Fatalf("volume for %s = %q, present %t, want demo", id, name, exists)
			}
			args := []string{"delete", "demo"}
			if remove {
				args = append(args, "--volumes")
			}
			if got := sandboxCLI(t, dir, adapter, "yes\n", args...); got.exitCode != 0 {
				t.Fatalf("delete = %+v", got)
			}
			if _, err := adapter.Status(t.Context(), id); !errors.Is(err, backend.ErrNotFound) {
				t.Errorf("sandbox after delete: %v, want ErrNotFound", err)
			}
			if _, exists := adapter.VolumeName(id); exists == remove {
				t.Errorf("volume present = %t with --volumes=%t", exists, remove)
			}
			if replacement := createTestSandbox(t, dir, adapter); replacement == id {
				t.Errorf("recreating demo reused its former identifier %s", id)
			}
		})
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

type failedCreate struct {
	backend.Backend
	partial bool
}

func (b failedCreate) Create(ctx context.Context, request backend.SandboxRequest) error {
	if b.partial {
		if err := b.Backend.Create(ctx, request); err != nil {
			return err
		}
	}
	return errors.New("test backend could not finish creating the sandbox")
}

func (b failedCreate) Delete(ctx context.Context, id backend.ID, expected backend.SandboxName, options backend.DeleteOptions) error {
	if b.partial {
		return errors.New("test backend could not finish deleting the sandbox")
	}
	return b.Backend.Delete(ctx, id, expected, options)
}

func TestFailedCreateKeepsTheRecordOnlyWhenBackendCleanupIsNeeded(t *testing.T) {
	for _, partial := range []bool{false, true} {
		t.Run(fmt.Sprintf("part remains %t", partial), func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "state")
			adapter := fake.New("podman")
			failed := sandboxCLI(t, dir, failedCreate{adapter, partial}, "", "create", "demo", "--backend", "podman")
			if failed.exitCode != 1 || failed.stdout != "" {
				t.Fatalf("failed create = %+v", failed)
			}
			listed := sandboxCLI(t, dir, adapter, "", "list")
			if listed.exitCode != 0 || strings.Contains(listed.stdout, "demo") != partial {
				t.Fatalf("list after failure = %+v, want record present %t", listed, partial)
			}
			if partial {
				if !strings.Contains(failed.stderr, "prompt-jail delete demo --volumes") {
					t.Errorf("the failed cleanup did not name the recovery command: %+v", failed)
				}
				if got := sandboxCLI(t, dir, adapter, "yes\n", "delete", "demo", "--volumes"); got.exitCode != 0 {
					t.Fatalf("delete after partial create = %+v", got)
				}
			}
			createTestSandbox(t, dir, adapter)
		})
	}
}

type confirmAfterReplacement struct {
	answer  *strings.Reader
	replace func()
}

func (r *confirmAfterReplacement) Read(buf []byte) (int, error) {
	if r.replace != nil {
		r.replace()
		r.replace = nil
	}
	return r.answer.Read(buf)
}

func TestDeleteConfirmationDoesNotApplyToAReplacementSandbox(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	createTestSandbox(t, dir, adapter)
	root := newSandboxTestRoot(dir, map[string]backend.Backend{"podman": adapter})
	var replacement backend.ID
	root.SetIn(&confirmAfterReplacement{
		answer: strings.NewReader("yes\n"),
		replace: func() {
			if deleted := sandboxCLI(t, dir, adapter, "yes\n", "delete", "demo"); deleted.exitCode != 0 {
				t.Fatalf("concurrent delete = %+v", deleted)
			}
			replacement = createTestSandbox(t, dir, adapter)
		},
	})
	deleted := executeOn(root, []string{"delete", "demo", "--volumes"})
	if deleted.exitCode != 1 || !strings.Contains(deleted.stderr, "changed since confirmation") {
		t.Fatalf("delete after replacement = %+v, want stale confirmation failure", deleted)
	}
	if _, err := adapter.Status(t.Context(), replacement); err != nil {
		t.Errorf("the replacement sandbox did not survive: %v", err)
	}
}

func TestPreviewExplainsAnUnavailableBackendOrMissingRecord(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	for _, tc := range []struct {
		args []string
		why  string
	}{
		{[]string{"create", "demo", "--backend", "podman"}, "adapter"},
		{[]string{"start", "demo"}, "no sandbox named"},
		{[]string{"stop", "demo"}, "no sandbox named"},
		{[]string{"delete", "demo"}, "no sandbox named"},
	} {
		args := append(tc.args, "--dry-run", "--output", "json")
		got := sandboxCLI(t, dir, nil, "", args...)
		var result struct {
			DryRun      bool   `json:"dry_run"`
			BlockReason string `json:"block_reason"`
		}
		if err := json.Unmarshal([]byte(got.stdout), &result); got.exitCode != 0 || err != nil || !result.DryRun || !strings.Contains(result.BlockReason, tc.why) || !strings.HasSuffix(result.BlockReason, ".") {
			t.Errorf("%q = %+v, want a preview explaining %q", args, got, tc.why)
		}
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("preview touched the state directory: %v", err)
	}
}

type failedCreateLeavingVolumes struct{ backend.Backend }

func (b failedCreateLeavingVolumes) Create(ctx context.Context, request backend.SandboxRequest) error {
	if err := b.Backend.Create(ctx, request); err != nil {
		return err
	}
	return errors.Join(b.Backend.Delete(ctx, request.ID, request.EffectiveName(), backend.DeleteOptions{}), errors.New("test backend left only volumes"))
}

func TestFailedCreateCleansUpVolumesWithoutAVisibleSandbox(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	spy := &recordCreate{Backend: failedCreateLeavingVolumes{adapter}}
	failed := sandboxCLI(t, dir, spy, "", "create", "demo", "--backend", "podman")
	if failed.exitCode != 1 || spy.id == "" {
		t.Fatalf("failed create = %+v, request ID %q", failed, spy.id)
	}
	if _, exists := adapter.VolumeName(spy.id); exists {
		t.Errorf("volumes for failed create %q remain", spy.id)
	}
	if got := sandboxCLI(t, dir, adapter, "", "list", "--output", "json"); got != (execution{stdout: "{\"sandboxes\":[]}\n"}) {
		t.Errorf("list after cleanup = %+v", got)
	}
}

type recordCreate struct {
	backend.Backend
	id backend.ID
}

func (b *recordCreate) Create(ctx context.Context, request backend.SandboxRequest) error {
	b.id = request.ID
	return b.Backend.Create(ctx, request)
}

type unsuitableNetwork struct {
	backend.Backend
	started bool
}

func (b *unsuitableNetwork) Status(ctx context.Context, id backend.ID) (backend.Status, error) {
	status, err := b.Backend.Status(ctx, id)
	status.Network = backend.Network{}
	return status, err
}

func (b *unsuitableNetwork) Start(ctx context.Context, id backend.ID, expected backend.SandboxName) error {
	b.started = true
	return b.Backend.Start(ctx, id, expected)
}

func TestStartRefusesAnInvalidNetworkBeforeCallingBackendStart(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	createTestSandbox(t, dir, adapter)
	invalid := &unsuitableNetwork{Backend: adapter}
	started := sandboxCLI(t, dir, invalid, "", "start", "demo")
	if started.exitCode != 1 || !strings.Contains(started.stderr, "the sandbox is stopped: the network check failed for sandbox") || invalid.started {
		t.Fatalf("start = %+v, backend Start called %t, want refusal before Start", started, invalid.started)
	}
}

type differentIdentity struct{ backend.Backend }

func (b differentIdentity) Status(ctx context.Context, id backend.ID) (backend.Status, error) {
	status, err := b.Backend.Status(ctx, id)
	status.Name = "private-name"
	status.ID = "private-id"
	return status, err
}

func TestStartStopAndDeleteRefuseARecordThatDoesNotMatchTheBackendIdentity(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	id := createTestSandbox(t, dir, adapter)
	if started := sandboxCLI(t, dir, adapter, "", "start", "demo"); started.exitCode != 0 {
		t.Fatalf("start = %+v", started)
	}
	for _, args := range [][]string{{"start", "demo"}, {"stop", "demo"}, {"delete", "demo", "--volumes"}} {
		got := sandboxCLI(t, dir, differentIdentity{adapter}, "yes\n", args...)
		if got.exitCode != 1 || !strings.Contains(got.stderr, `identity mismatch for sandbox "demo"`) || strings.Contains(got.stderr, "private-") || !strings.Contains(got.stderr, string(id)) {
			t.Errorf("%q = %+v, want the backend identity refusal", args, got)
		}
		if !strings.Contains(got.stderr, "prompt-jail list --help") || strings.Contains(got.stderr, "to check the status before retrying") {
			t.Errorf("%v should point to the identity checks: %s", args, got.stderr)
		}
		if args[0] == "delete" && !strings.Contains(got.stderr, "Deletion stopped before changing the sandbox or its record") {
			t.Errorf("delete = %+v, want the refusal to explain that the record and sandbox were kept", got)
		}
	}
	status, err := adapter.Status(t.Context(), id)
	if err != nil || !status.Running {
		t.Errorf("sandbox after refusals = %+v, %v, want running", status, err)
	}
	if _, present := adapter.VolumeName(id); !present {
		t.Errorf("volume for %s was removed despite the identity mismatch", id)
	}
}

type mismatchOnDelete struct{ backend.Backend }

func (b mismatchOnDelete) Delete(context.Context, backend.ID, backend.SandboxName, backend.DeleteOptions) error {
	return fmt.Errorf("private label: %w", backend.ErrIdentityMismatch)
}

func TestDeleteIdentityMismatchAtBackendPreservesRecordAndPointsToIdentityChecks(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := fake.New("podman")
	id := createTestSandbox(t, dir, b)
	for _, opts := range [][]string{nil, {"--volumes"}} {
		got := sandboxCLI(t, dir, mismatchOnDelete{b}, "yes\n", append([]string{"delete", "demo"}, opts...)...)
		if got.exitCode != 1 || !strings.Contains(got.stderr, "prompt-jail list --help") || strings.Contains(got.stderr, "private label") {
			t.Errorf("backend identity mismatch: %+v", got)
		}
		if listed := sandboxCLI(t, dir, b, "", "list"); !strings.Contains(listed.stdout, string(id)) {
			t.Errorf("lost the original record: %+v", listed)
		}
	}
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
	_, blocker, _ := strings.Cut(strings.TrimSpace(doubleBlock.stdout), "Cannot run now: ")
	if refused.exitCode != 1 || refused.stdout != "" || blocker == "" || !strings.Contains(refused.stderr, blocker) {
		t.Errorf("expected both preview blockers in create error: %+v", refused)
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

func TestListReportsThePathAndReasonWhenAStateRecordIsInvalid(t *testing.T) {
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	if err := os.Mkdir(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ file, record, hint string }{
		{"sandbox-demo.json", `{"name":"demo","id":"demo-id","backend":"podman","schema_version":2}`, "Use a build that supports that version"},
		{"sandbox-demo.json", `{"name":"demo","id":"demo-id","backend":"podman"}`, "Restore an intact record"},
		{"sandbox-demo.json", `{"name":`, "Restore an intact record"},
		{"sandbox-demo.json", "garbage", "the record is not valid JSON"},
		{"sandbox-demo.json", `{"name":true}`, `field "name" must be a string`},
		{"sandbox-demo.json", `{"name":"demo","id":"demo-id","backend":"","schema_version":1}`, "Restore an intact record"},
		{"sandbox-Bad.json", `{}`, "Restore an intact record"},
	} {
		path := filepath.Join(stateDir, tc.file)
		if err := os.WriteFile(path, []byte(tc.record), 0600); err != nil {
			t.Fatal(err)
		}
		got := sandboxCLI(t, stateDir, nil, "", "list")
		if got.exitCode != 1 || got.stdout != "" || !strings.Contains(got.stderr, fmt.Sprintf("%q", path)) || !strings.Contains(got.stderr, tc.hint) {
			t.Errorf("list with invalid record %s = %+v, want the record path and %q", tc.record, got, tc.hint)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}

func TestListShowsReadableSandboxesAlongsideInvalidRecords(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	createTestSandbox(t, dir, adapter)
	path := filepath.Join(dir, "sandbox-broken.json")
	if err := os.WriteFile(path, []byte(`{"name":`), 0600); err != nil {
		t.Fatal(err)
	}
	unsafePath := filepath.Join(dir, "sandbox-unsafe.json")
	if err := os.WriteFile(unsafePath, []byte(`{"schema_version":1,"name":"bad\n\u001b[2J"}`), 0600); err != nil {
		t.Fatal(err)
	}
	newer := filepath.Join(dir, "sandbox-newer.json")
	if err := os.WriteFile(newer, []byte(`{"schema_version":7}`), 0600); err != nil {
		t.Fatal(err)
	}
	quotedPath := fmt.Sprintf("%q", path)

	got := sandboxCLI(t, dir, adapter, "", "list", "--output", "json")
	if got.exitCode != 0 || got.stderr != "" {
		t.Fatalf("list = %+v, want a result with the readable record", got)
	}
	var report struct {
		Sandboxes []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"sandboxes"`
		RecordErrors []struct{ Path, Kind, Message string } `json:"record_errors"`
		RecordAdvice string                                 `json:"record_advice"`
	}
	if err := json.Unmarshal([]byte(got.stdout), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Sandboxes) != 1 || report.Sandboxes[0].Name != "demo" || report.Sandboxes[0].Status != "stopped" {
		t.Errorf("sandboxes = %+v, want the stopped sandbox demo", report.Sandboxes)
	}
	if len(report.RecordErrors) != 3 {
		t.Fatalf("record_errors = %+v, want three skipped records", report.RecordErrors)
	}
	for i, path := range []string{path, newer, unsafePath} {
		want := "damaged"
		if path == newer {
			want = "unsupported_version"
		}
		problem := report.RecordErrors[i]
		if problem.Path != path || problem.Kind != want || !strings.HasSuffix(problem.Message, ".") {
			t.Errorf("record error = %+v, want path %q and kind %s", problem, path, want)
		}
	}
	if strings.Contains(report.RecordAdvice, "in text") || !strings.Contains(report.RecordAdvice, `kind "damaged"`) {
		t.Errorf("repair guidance should exclude newer schema versions: %q", report.RecordAdvice)
	}
	if !strings.Contains(report.RecordAdvice, "each affected sandbox") || !strings.HasSuffix(report.RecordAdvice, ".") {
		t.Errorf("want complete advice for each affected sandbox, got %q", report.RecordAdvice)
	}
	if !strings.Contains(report.RecordAdvice, "trusted backup") || strings.Count(got.stdout, "trusted backup") != 1 {
		t.Errorf("want one shared recovery hint, got %s", got.stdout)
	}

	plain := sandboxCLI(t, dir, adapter, "", "list")
	if plain.exitCode != 0 || plain.stderr != "" || !strings.Contains(plain.stdout, "demo") ||
		!strings.Contains(plain.stdout, "Skipped sandbox records") || !strings.Contains(plain.stdout, quotedPath) {
		t.Errorf("list = %+v, want the readable sandbox and a skipped-record warning", plain)
	}
	if !strings.Contains(plain.stdout, `bad\n\x1b[2J`) || strings.Contains(plain.stdout, "\x1b") {
		t.Errorf("list = %q, want escaped control characters in the skipped record", plain.stdout)
	}
	if strings.Contains(plain.stdout, `kind "damaged"`) || !strings.Contains(plain.stdout, `marked "Damaged record"`) {
		t.Errorf("text and JSON should give the same recovery advice: %q", plain.stdout)
	}
	if strings.Count(plain.stdout, "check the backend") != 1 || !strings.Contains(plain.stdout, "move the damaged record") {
		t.Errorf("list = %q, want recovery steps without a backup", plain.stdout)
	}
	if strings.Contains(plain.stdout, "before retrying") {
		t.Errorf("list = %q, a partial result needs no retry", plain.stdout)
	}
}

func TestListReportsEachUnreadableRecordOnItsOwnLine(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(dir, "sandbox-first.json")
	second := filepath.Join(dir, "sandbox-second.json")
	var details string
	for _, path := range []string{first, second} {
		if err := os.WriteFile(path, []byte(`{"schema_version":7}`), 0600); err != nil {
			t.Fatal(err)
		}
		details += fmt.Sprintf("  Unsupported version: %q: unsupported schema version 7. Use a build that supports that version.\n", path)
	}
	for _, format := range []string{"text", "json"} {
		got := sandboxCLI(t, dir, nil, "", "list", "--output", format)
		want := "Skipped sandbox records:\n" + details + "\nprompt-jail: [no_readable_records] could not read any sandbox records.\n"
		if got != (execution{exitCode: 1, stderr: want}) {
			t.Errorf("list --output %s = %+v, want exit 1 and stderr %q", format, got, want)
		}
	}
}

func TestListIdentifiesWhyEachStatusIsUnknown(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, adapter := range map[string]string{"alpha": "podman", "beta": "proxmox"} {
		path := filepath.Join(dir, "sandbox-"+name+".json")
		record := fmt.Sprintf(`{"schema_version":1,"name":%q,"id":%q,"backend":%q}`, name, name+"-id", adapter)
		if err := os.WriteFile(path, []byte(record), 0600); err != nil {
			t.Fatal(err)
		}
	}
	got := sandboxCLI(t, dir, fake.New("podman"), "", "list")
	plain := strings.Join(strings.Fields(got.stdout), " ")
	if got.exitCode != 0 || got.stderr != "" ||
		!strings.Contains(plain, "alpha alpha-id podman unknown (sandbox not found)") ||
		!strings.Contains(plain, "beta beta-id proxmox unknown (adapter unavailable)") {
		t.Errorf("list = %+v, want the reason next to each unknown status", got)
	}
}

func TestListExplainsWhenTheStatePathIsAFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	got := sandboxCLI(t, path, nil, "", "list", "--output", "json")
	checkStoreError(t, got, path, "not_directory")
	if got.exitCode != 1 || got.stdout != "" || strings.Contains(got.stderr, "[no_readable_records]") ||
		!strings.Contains(got.stderr, "Check that the state path and its parents are directories") {
		t.Errorf("list = %+v, want guidance about the state path", got)
	}
}

func TestListRejectsOversizedRecords(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	createTestSandbox(t, dir, adapter)
	path := filepath.Join(dir, "sandbox-large.json")
	record := `{"schema_version":1,"name":"large","id":"large-id","backend":"podman"}` + strings.Repeat(" ", 64<<10)
	if err := os.WriteFile(path, []byte(record), 0600); err != nil {
		t.Fatal(err)
	}
	got := sandboxCLI(t, dir, adapter, "", "list")
	if got.exitCode != 0 || !strings.Contains(got.stdout, "demo") || !strings.Contains(got.stdout, "exceeds 65536 bytes") {
		t.Errorf("list = %+v, want the healthy record and a size warning", got)
	}
}

type replacedAfterStart struct {
	backend.Backend
	stopCalled bool
	startErr   error
}

func (b *replacedAfterStart) Start(ctx context.Context, id backend.ID, expected backend.SandboxName) error {
	if err := b.Backend.Start(ctx, id, expected); err != nil {
		return err
	}
	return b.startErr
}

func (b *replacedAfterStart) Status(ctx context.Context, id backend.ID) (backend.Status, error) {
	status, err := b.Backend.Status(ctx, id)
	if status.Running {
		status.Name = "replacement"
	}
	return status, err
}

func (b *replacedAfterStart) Stop(ctx context.Context, id backend.ID, expected backend.SandboxName) error {
	b.stopCalled = true
	return b.Backend.Stop(ctx, id, expected)
}

func TestStartDoesNotStopAReplacementAfterAnIdentityMismatch(t *testing.T) {
	for _, startErr := range []error{nil, errors.New("start failed"), context.Canceled} {
		dir := filepath.Join(t.TempDir(), "state")
		adapter := &replacedAfterStart{Backend: fake.New("podman"), startErr: startErr}
		createTestSandbox(t, dir, adapter)
		got := sandboxCLI(t, dir, adapter, "", "start", "demo")
		if got.exitCode != 1 || adapter.stopCalled || !strings.Contains(got.stderr, "identity mismatch") || !strings.Contains(got.stderr, "may still be running") {
			t.Errorf("start error %v: got %+v, stop called = %t, want a warning and no stop on the replacement", startErr, got, adapter.stopCalled)
		}
	}
}

type failedWithOtherIdentity struct {
	backend.Backend
	onlyVolumes bool
}

func (b failedWithOtherIdentity) Create(ctx context.Context, req backend.SandboxRequest) error {
	req.Name = "unrelated"
	if err := b.Backend.Create(ctx, req); err != nil {
		return err
	}
	if b.onlyVolumes {
		if err := b.Backend.Delete(ctx, req.ID, req.EffectiveName(), backend.DeleteOptions{}); err != nil {
			return err
		}
	}
	return errors.New("private collision diagnostic")
}

func TestCreateFailureCannotDeleteAnotherIdentity(t *testing.T) {
	for _, onlyVolumes := range []bool{false, true} {
		dir := filepath.Join(t.TempDir(), "state")
		adapter := fake.New("podman")
		spy := &recordCreate{Backend: failedWithOtherIdentity{adapter, onlyVolumes}}
		got := sandboxCLI(t, dir, spy, "", "create", "demo", "--backend", "podman")
		if got.exitCode != 1 || strings.Contains(got.stderr, "private collision") || !strings.Contains(got.stderr, "identity mismatch") || !strings.Contains(got.stderr, "prompt-jail list --help") {
			t.Errorf("create = %+v, want safe identity warning", got)
		}
		if name, ok := adapter.VolumeName(spy.id); !ok || name != "unrelated" {
			t.Errorf("unrelated volume = %s, %t, want untouched", name, ok)
		}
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
	if got.exitCode != 0 || !strings.Contains(got.stdout, "Cannot run now:\n  Damaged record:") || !strings.Contains(got.stdout, "trusted backup") || !strings.Contains(got.stdout, "no volume reference") || strings.Contains(got.stdout, "Save the name") || !strings.Contains(got.stdout, "Keep the original file") {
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
	}
}

func TestHelpExplainsTheListFailureReport(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"list", "--help"}} {
		got := executeOn(newRootCommand(), args)
		help := strings.Join(strings.Fields(got.stdout), " ")
		if got.exitCode != 0 || got.stderr != "" || !strings.Contains(help, "plain text on stderr") {
			t.Errorf("%v should explain where to read the report when every record fails", args)
		}
	}
}

func TestListHelpWrapsIdentitySteps(t *testing.T) {
	got := executeOn(newRootCommand(), []string{"list", "--help"})
	help, _, _ := strings.Cut(got.stdout, "Usage:")
	for _, line := range strings.Split(help, "\n") {
		if len(line) > 80 {
			t.Errorf("long help line: %s", line)
		}
	}
	for _, phrase := range []string{"1. Do not delete", "trusted backup", "plain text on stderr"} {
		if !strings.Contains(help, phrase) {
			t.Errorf("missing help: %s", phrase)
		}
	}
}

func checkStoreError(t *testing.T, got execution, path, kind string) {
	t.Helper()
	tag := "[store_unreadable]"
	if kind == "unsafe_directory" {
		tag = "[store_unsafe]"
	}
	if got.exitCode != 1 || got.stdout != "" || !strings.HasSuffix(got.stderr, ".\n") ||
		!strings.HasPrefix(got.stderr, "prompt-jail: "+tag) || strings.Count(got.stderr, "\n") != 1 ||
		(path != "" && !strings.Contains(got.stderr, path)) {
		t.Errorf("want plain store error %s for %q, got %+v", kind, path, got)
	}
}

type requireDeadline struct{ backend.Backend }

func (b requireDeadline) Status(ctx context.Context, id backend.ID) (backend.Status, error) {
	if _, ok := ctx.Deadline(); !ok {
		return backend.Status{}, errors.New("unbounded status request")
	}
	return b.Backend.Status(ctx, id)
}

func TestListBoundsEachStatusRequest(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := fake.New("podman")
	createTestSandbox(t, dir, b)
	got := sandboxCLI(t, dir, requireDeadline{b}, "", "list", "--output", "json")
	if got.exitCode != 0 || !strings.Contains(got.stdout, `"status":"stopped"`) {
		t.Fatalf("want bounded status request, got %+v", got)
	}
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
		if strings.Contains(message, "planned") || !strings.Contains(message, "custom") || !strings.Contains(message, "backend") {
			t.Errorf("%v: %s", args, message)
		}
	}
}

type ineffectiveStop struct{ unverifiedNetwork }

func (ineffectiveStop) Stop(context.Context, backend.ID, backend.SandboxName) error { return nil }

func TestFailedStartReportsIfCleanupLeavesTheSandboxRunning(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	createTestSandbox(t, dir, adapter)
	got := sandboxCLI(t, dir, ineffectiveStop{unverifiedNetwork{adapter}}, "", "start", "demo")
	if got.exitCode != 1 || !strings.Contains(got.stderr, "still running") || !strings.Contains(got.stderr, "prompt-jail stop demo") || strings.Contains(got.stderr, "is stopped") {
		t.Errorf("failed start with ineffective cleanup: %+v", got)
	}
}

func TestUnavailableCreationExplainsPreviewLimitInBothModes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	for _, args := range [][]string{{"create", "demo", "--backend", "podman"}, {"create", "demo", "--backend", "podman", "--dry-run"}} {
		got := sandboxCLI(t, dir, nil, "", args...)
		if message := got.stdout + got.stderr; strings.Contains(message, "planned") || strings.Contains(message, "README") || !strings.Contains(message, "prompt-jail build") || !strings.Contains(message, "only preview") {
			t.Errorf("%v: %s", args, message)
		}
	}
}

type unavailableAfterStop struct {
	unverifiedNetwork
	stopped  bool
	mismatch bool
}

func (b *unavailableAfterStop) Stop(ctx context.Context, id backend.ID, name backend.SandboxName) error {
	if err := b.Backend.Stop(ctx, id, name); err != nil {
		return err
	}
	b.stopped = true
	return nil
}

func (b *unavailableAfterStop) Status(ctx context.Context, id backend.ID) (backend.Status, error) {
	if b.stopped {
		if b.mismatch {
			return differentIdentity{b.Backend}.Status(ctx, id)
		}
		return backend.Status{}, errors.New("private status failure")
	}
	return b.unverifiedNetwork.Status(ctx, id)
}

func TestMismatchDuringStopVerificationPointsToIdentityChecks(t *testing.T) {
	for _, command := range []string{"stop", "start"} {
		dir := filepath.Join(t.TempDir(), "state")
		adapter := fake.New("podman")
		createTestSandbox(t, dir, adapter)
		b := &unavailableAfterStop{unverifiedNetwork: unverifiedNetwork{adapter}, mismatch: true}
		got := sandboxCLI(t, dir, b, "", command, "demo")
		if !b.stopped || got.exitCode != 1 || !strings.Contains(got.stderr, "prompt-jail list --help") || strings.Contains(got.stderr, "private-") {
			t.Errorf("%s: %+v", command, got)
		}
	}
}

func TestFailedStartReportsUnverifiedCleanupWithoutPrivateDetails(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	createTestSandbox(t, dir, adapter)
	b := &unavailableAfterStop{unverifiedNetwork: unverifiedNetwork{adapter}}
	got := sandboxCLI(t, dir, b, "", "start", "demo")
	if !b.stopped || got.exitCode != 1 || !strings.Contains(got.stderr, "may still be running") || !strings.Contains(got.stderr, "prompt-jail list") || strings.Contains(got.stderr, "private status failure") {
		t.Errorf("unverified cleanup: %+v", got)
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

func TestDeleteResultIdentifiesKeptVolumesAfterNameReuse(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := fake.New("podman")
	original := createTestSandbox(t, dir, b)
	deleted := sandboxCLI(t, dir, b, "yes\n", "delete", "demo", "--output", "json")
	var saved struct {
		Name          backend.SandboxName
		ID            backend.ID
		Backend       string
		RemoveVolumes *bool  `json:"remove_volumes"`
		Reference     string `json:"volume_reference"`
	}
	if deleted.exitCode != 0 || json.Unmarshal([]byte(deleted.stdout), &saved) != nil ||
		saved.ID != original || saved.Backend != "podman" || saved.Name != "demo" ||
		saved.RemoveVolumes == nil || *saved.RemoveVolumes {
		t.Fatalf("want the backend and both labels of any kept volumes, got %+v", deleted)
	}
	fresh := createTestSandbox(t, dir, b)
	if saved.Reference != filepath.Join(dir, "volume-reference.demo.podman."+string(original)+".json") {
		t.Fatalf("unexpected reference path: %q", saved.Reference)
	}
	data, err := os.ReadFile(saved.Reference)
	var reference struct{ Name, ID, Backend string }
	if err != nil || json.Unmarshal(data, &reference) != nil || reference.ID != string(original) || reference.Name != "demo" || reference.Backend != "podman" {
		t.Fatalf("kept volume reference after name reuse: %s, %v", data, err)
	}
	refs := sandboxCLI(t, dir, nil, "", "list", "--volume-references", "--output", "json")
	var inventory struct {
		References []struct{ Name, ID, Backend, Path string } `json:"volume_references"`
	}
	if refs.exitCode != 0 || json.Unmarshal([]byte(refs.stdout), &inventory) != nil || len(inventory.References) != 1 ||
		inventory.References[0].ID != string(original) || inventory.References[0].Path != saved.Reference || strings.Contains(refs.stdout, string(fresh)) {
		t.Errorf("saved reference after name reuse: %+v", refs)
	}
	if err := b.Delete(t.Context(), saved.ID, saved.Name, backend.DeleteOptions{RemoveVolumes: true}); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.VolumeName(saved.ID); ok {
		t.Error("original volume was not removed")
	}
	if _, ok := b.VolumeName(fresh); !ok {
		t.Error("new sandbox lost its volume")
	}
}

func TestStopChecksTheFinalStateBeforeReportingSuccess(t *testing.T) {
	for _, tc := range []struct{ label, want string }{
		{"ineffective", "still running"},
		{"unverified", "may still be running"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "state")
			b := fake.New("podman")
			createTestSandbox(t, dir, b)
			if got := sandboxCLI(t, dir, b, "", "start", "demo"); got.exitCode != 0 {
				t.Fatal(got.stderr)
			}
			var adapter backend.Backend = ineffectiveStop{unverifiedNetwork{b}}
			if tc.label == "unverified" {
				adapter = &unavailableAfterStop{unverifiedNetwork: unverifiedNetwork{b}}
			}
			got := sandboxCLI(t, dir, adapter, "", "stop", "demo", "--output", "json")
			if got.exitCode != 1 || got.stdout != "" || !strings.Contains(got.stderr, tc.want) || strings.Contains(got.stderr, "private status failure") {
				t.Errorf("stop = %+v", got)
			}
		})
	}
}

func TestLifecycleHelpExplainsRelativeStatePaths(t *testing.T) {
	for _, command := range []string{"list", "start", "stop", "delete", "create"} {
		got := executeOn(newRootCommand(), []string{command, "--help"})
		if command != "list" {
			if !strings.Contains(got.stdout, "prompt-jail list --help") {
				t.Errorf("%s help must point to the state path rules", command)
			}
			continue
		}
		if !strings.Contains(got.stdout, "XDG_STATE_HOME") || !strings.Contains(got.stdout, "LOCALAPPDATA") || !strings.Contains(got.stdout, "relative") {
			t.Errorf("%s help omits the fallback for relative paths", command)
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
		if got.exitCode != 1 || !strings.Contains(got.stderr, "invalid adapter registration") || strings.Contains(got.stderr, "unavailable") || strings.Contains(got.stderr, "[y/N]") {
			t.Errorf("%v: %+v", args, got)
		}
	}
	got := run("list", "--output", "json")
	if got.exitCode != 0 || !strings.Contains(got.stdout, `"status_reason":"adapter_unavailable"`) ||
		strings.Contains(got.stdout, `"status_detail"`) ||
		!strings.Contains(got.stdout, `"adapter_problem":"invalid_registration"`) ||
		!strings.Contains(got.stdout, "invalid adapter registration") || strings.Contains(got.stdout, "second") ||
		!strings.Contains(got.stdout, `"name":"healthy"`) || !strings.Contains(got.stdout, `"status":"stopped"`) {
		t.Errorf("wrong adapter used: %+v", got)
	}
}

func TestCreateConflictPointsToTheRecordEvenWhenListSkipsIt(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "sandbox-broken.json")
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, adapter := range []backend.Backend{nil, fake.New("podman")} {
		for _, preview := range []bool{false, true} {
			args := []string{"create", "broken", "--backend", "podman"}
			want := 1
			if preview {
				args = append(args, "--dry-run")
				want = 0
			}
			got := sandboxCLI(t, dir, adapter, "", args...)
			msg := got.stdout + got.stderr
			if got.exitCode != want || !strings.Contains(msg, fmt.Sprintf("%q", path)) || !strings.Contains(msg, "skipped") || strings.Contains(msg, "state check also failed") || strings.Contains(msg, "to see the existing record") {
				t.Errorf("conflict with a damaged record: %+v", got)
			}
		}
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "{" {
		t.Fatalf("damaged record changed: %q, %v", data, err)
	}
}

func TestDeleteVolumesWithoutAnAdapterKeepsTheRecordForRetry(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := fake.New("podman")
	id := createTestSandbox(t, dir, b)
	for _, tc := range []struct {
		args []string
		exit int
	}{
		{[]string{"delete", "demo", "--volumes", "--dry-run"}, 0},
		{[]string{"delete", "demo", "--volumes", "--dry-run", "--output", "json"}, 0},
		{[]string{"delete", "demo", "--volumes"}, 1},
	} {
		got := sandboxCLI(t, dir, nil, "yes\n", tc.args...)
		msg := got.stdout + got.stderr
		if got.exitCode != tc.exit || !strings.Contains(msg, "Keep the record") || !strings.Contains(msg, "prompt-jail delete demo --volumes") || !strings.Contains(msg, "name label") || strings.Contains(msg, "move the record") || strings.Contains(msg, "[y/N]") {
			t.Errorf("%v should explain how to retry with the right adapter: %+v", tc.args, got)
		}
	}
	if got := sandboxCLI(t, dir, b, "", "list"); got.exitCode != 0 || !strings.Contains(got.stdout, string(id)) {
		t.Errorf("lost original record: %+v", got)
	}
}

func TestLifecycleHelpExplainsLimitsOnChanges(t *testing.T) {
	for _, command := range []string{"create", "start", "stop", "delete"} {
		got := executeOn(newRootCommand(), []string{command, "--help"})
		help := strings.Join(strings.Fields(got.stdout), " ")
		if !strings.Contains(help, "10 seconds for the lock") || !strings.Contains(help, "10 minutes for the change") || !strings.Contains(help, "lock timeout") || !strings.Contains(help, "check the outcome") {
			t.Errorf("%s help omits the lock wait or change limit", command)
		}
		if (command == "create" || command == "start") && !strings.Contains(help, "30 seconds for cleanup") {
			t.Errorf("%s help omits the cleanup limit", command)
		}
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
			if got.exitCode != 1 || !strings.Contains(got.stderr, "invalid adapter registration") || got.stdout != "" {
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
	if got.exitCode != 1 || !strings.Contains(got.stderr, "invalid adapter registration") {
		t.Errorf("typed nil adapter: %+v", got)
	}
}

func newSandboxTestRootWithAdapter(dir string, b backend.Backend) *cobra.Command {
	registry := prerequisiteRegistry{backends: knownBackends()}
	registry.backends[0].Adapter = b
	return newRootCommandWithDependencies(registry, setupCanPrompt, func() (string, error) { return dir, nil })
}

func TestDeleteWithoutAnAdapterExplainsHowToKeepVolumeLabels(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	createTestSandbox(t, dir, fake.New("podman"))
	got := sandboxCLI(t, dir, nil, "", "delete", "demo")
	if got.exitCode != 1 || !strings.Contains(got.stderr, "Save the identifier") || !strings.Contains(got.stderr, "--volumes") || !strings.Contains(got.stderr, "move the record") {
		t.Errorf("missing archive warning: %+v", got)
	}
	for _, line := range strings.Split(got.stderr, "\n") {
		if len(line) > 180 {
			t.Errorf("long error: %s", line)
		}
	}
}

func TestListingAndDeletionHelpKeepUsageNearTheTop(t *testing.T) {
	for _, name := range []string{"list", "delete"} {
		got := executeOn(newRootCommand(), []string{name, "--help"})
		before, _, ok := strings.Cut(got.stdout, "Usage:")
		if !ok || strings.Count(before, "\n") > 30 {
			t.Errorf("%s help has %d lines before usage", name, strings.Count(before, "\n"))
		}
	}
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

func TestDeleteWithoutAdapterOffersRetryBeforeManualRecovery(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	createTestSandbox(t, dir, fake.New("podman"))
	for _, args := range [][]string{{"delete", "demo"}, {"delete", "demo", "--dry-run"}} {
		got := sandboxCLI(t, dir, nil, "", args...)
		msg := got.stdout + got.stderr
		if !strings.Contains(msg, "Keep the record") || !strings.Contains(msg, "prompt-jail delete demo --volumes") ||
			!strings.Contains(msg, "Manual recovery is an alternative") || !strings.Contains(msg, "no volume reference") {
			t.Errorf("incomplete advice: %+v", got)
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
		if json.Unmarshal([]byte(got.stdout), &preview) != nil || len(preview.Details) < 2 || len(preview.Reason) > 120 || strings.Contains(got.stdout, "skipped") {
			t.Errorf("expected short reason and steps: %+v", got)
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
		strings.Contains(got.stdout, "status_detail") {
		t.Errorf("unrecognized backend listing: %+v", got)
	}
	for _, args := range [][]string{{"delete", "old"}, {"delete", "old", "--dry-run"}} {
		got := sandboxCLI(t, dir, nil, "yes\n", args...)
		if msg := got.stdout + got.stderr; !strings.Contains(msg, "previous") || !strings.Contains(msg, "verify") || !strings.Contains(msg, "move the record") || strings.Count(msg, "backend administrator") != 1 || strings.Contains(msg, "mystery backend console") || strings.Contains(msg, "[y/N]") {
			t.Errorf("unknown backend recovery: %+v", got)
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
		if json.Unmarshal([]byte(got.stdout), &result) != nil || len(result.Details) < 2 || len(result.Details) > 6 || len(result.Reason) > 110 {
			t.Errorf("expected a short blocker with separate steps: %+v", got)
		}
		if name == "broken" && (!strings.Contains(result.Reason, "Damaged record") || !strings.Contains(strings.Join(result.Details, " "), "trusted backup")) {
			t.Errorf("missing repair instructions: %+v", got)
		}
	}
}

func TestDeleteMissingRecordPointsToSavedLabels(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := fake.New("podman")
	createTestSandbox(t, dir, b)
	if got := sandboxCLI(t, dir, b, "yes\n", "delete", "demo"); got.exitCode != 0 {
		t.Fatal(got)
	}
	for _, args := range [][]string{{"delete", "demo", "--volumes"}, {"delete", "demo", "--dry-run"}} {
		got := sandboxCLI(t, dir, b, "yes\n", args...)
		if !strings.Contains(got.stdout+got.stderr, "prompt-jail list --volume-references") || strings.Contains(got.stderr, "[y/N]") {
			t.Errorf("missing reference lookup: %+v", got)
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

// Inspect the same store between publishing the record and creating the
// sandbox, when Status would still report that the identifier is absent.
type inspectPendingCreate struct {
	backend.Backend
	inspect func()
}

func (b inspectPendingCreate) Create(ctx context.Context, req backend.SandboxRequest) error {
	b.inspect()
	return b.Backend.Create(ctx, req)
}

func TestPendingCreateIsBusyBeforeStatusAndDeleteConfirmation(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := fake.New("podman")
	createTestSandbox(t, dir, b)
	creating := inspectPendingCreate{Backend: b, inspect: func() {
		for _, args := range [][]string{{"list"}, {"list", "--output", "json"}} {
			got := sandboxCLI(t, dir, b, "", args...)
			if got.exitCode != 0 || !strings.Contains(got.stdout, "busy") || !strings.Contains(got.stdout, "stopped") || strings.Contains(got.stdout, "not_found") || strings.Contains(got.stdout, "prompt-jail delete") {
				t.Errorf("pending list: %+v", got)
			}
			if len(args) > 1 && (!strings.Contains(got.stdout, `"status_reason":"status_unverified","status_detail":"busy"`) || !strings.Contains(got.stdout, `"name":"pending"`)) {
				t.Errorf("missing busy status: %+v", got)
			}
		}
		preview := sandboxCLI(t, dir, nil, "", "delete", "pending", "--dry-run", "--output", "json")
		if preview.exitCode != 0 || strings.Contains(preview.stdout, "sandbox_deleted") || !strings.Contains(preview.stdout, `"block_details":`) ||
			!strings.Contains(preview.stdout, "busy") || !strings.Contains(preview.stdout, "unavailable in this build") ||
			!strings.Contains(preview.stdout, "both labels match") || !strings.Contains(preview.stdout, "delete --help") ||
			strings.Contains(preview.stdout, "move the record") {
			t.Errorf("preview should show both blockers without suggesting manual changes while busy: %+v", preview)
		}
		for _, preview := range []bool{false, true} {
			args := []string{"delete", "pending", "--volumes"}
			want := 1
			if preview {
				args = append(args, "--dry-run")
				want = 0
			}
			got := sandboxCLI(t, dir, b, "n\n", args...)
			if got.exitCode != want || !strings.Contains(got.stdout+got.stderr, "busy") || strings.Contains(got.stdout+got.stderr, ": The lock") || strings.Contains(got.stderr, "[y/N]") {
				t.Errorf("should refuse before confirmation: %+v", got)
			}
		}
	}}
	if got := sandboxCLI(t, dir, creating, "", "create", "pending", "--backend", "podman"); got.exitCode != 0 {
		t.Fatal(got)
	}
	if got := sandboxCLI(t, dir, b, "", "list"); got.exitCode != 0 || strings.Count(got.stdout, "stopped") != 2 {
		t.Errorf("after create: %+v", got)
	}
}

// Simulate a reference appearing after the preflight check, while the
// backend deletes the sandbox. The operator must be able to retry safely.
type referenceDuringDelete struct {
	backend.Backend
	path string
}

func (b referenceDuringDelete) Delete(ctx context.Context, id backend.ID, name backend.SandboxName, opts backend.DeleteOptions) error {
	if err := b.Backend.Delete(ctx, id, name, opts); err != nil {
		return err
	}
	return os.WriteFile(b.path, []byte("another reference"), 0600)
}

func TestDeleteReportsAReferenceConflictAfterBackendSuccess(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := fake.New("podman")
	id := createTestSandbox(t, dir, b)
	path := filepath.Join(dir, "volume-reference.demo.podman."+string(id)+".json")
	got := sandboxCLI(t, dir, referenceDuringDelete{b, path}, "yes\n", "delete", "demo")
	if got.exitCode != 1 || got.stdout != "" || !strings.Contains(got.stderr, "already exists") ||
		!strings.Contains(got.stderr, "The sandbox is absent from the backend") ||
		!strings.Contains(got.stderr, "record was kept") || !strings.Contains(got.stderr, "prompt-jail delete demo") {
		t.Fatalf("delete conflict: %+v", got)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "another reference" {
		t.Fatalf("conflicting reference changed: %q, %v", data, err)
	}
	archived := filepath.Join(filepath.Dir(dir), "archived.json")
	if err := os.Rename(path, archived); err != nil {
		t.Fatal(err)
	}
	if retry := sandboxCLI(t, dir, b, "yes\n", "delete", "demo"); retry.exitCode != 0 {
		t.Fatalf("retry: %+v", retry)
	}
	if data, err := os.ReadFile(path); err != nil || !strings.Contains(string(data), string(id)) {
		t.Fatalf("retry failed to save retained labels: %s %v", data, err)
	}
	if data, err := os.ReadFile(archived); err != nil || string(data) != "another reference" {
		t.Errorf("archived reference changed: %q, %v", data, err)
	}
	if _, ok := b.VolumeName(id); !ok {
		t.Fatal("retry removed retained volumes")
	}
}

func TestDeleteOfInterruptedCreateSkipsTheReferenceWhenNoVolumesExist(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	createTestSandbox(t, dir, fake.New("podman"))
	empty := fake.New("podman")
	got := sandboxCLI(t, dir, empty, "yes\n", "delete", "demo", "--output", "json")
	if got.exitCode != 0 || !strings.Contains(got.stdout, `"sandbox_deleted":false`) || strings.Contains(got.stdout, "volume_reference") || !strings.Contains(got.stdout, `"remove_volumes":false`) {
		t.Errorf("delete without backend objects: %+v", got)
	}
	if got := sandboxCLI(t, dir, nil, "", "list", "--volume-references", "--output", "json"); got.stdout != "{\"volume_references\":[]}\n" {
		t.Errorf("unexpected volume reference: %+v", got)
	}
}

func TestReferenceFailuresNameVolumeReferences(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "volume-reference.demo.podman.original.json")
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ path, want string }{{dir, "Damaged volume reference"}, {path, "could not list volume references"}} {
		got := sandboxCLI(t, tc.path, nil, "", "list", "--volume-references")
		if got.exitCode != 1 || !strings.Contains(got.stderr, tc.want) || strings.Contains(got.stderr, "the record is not valid JSON") {
			t.Errorf("reference diagnostic: %+v", got)
		}
	}
}

type privateNetworkReport struct {
	backend.Backend
	afterStart bool
}

func (b privateNetworkReport) Status(ctx context.Context, id backend.ID) (backend.Status, error) {
	status, err := b.Backend.Status(ctx, id)
	if status.Running == b.afterStart {
		const private backend.Peer = "private-peer-name\n"
		if b.afterStart {
			status.Network.Outbound = []backend.Peer{private, private}
		} else {
			status.Network.AgentContainerPeers = []backend.Peer{private}
		}
	}
	return status, err
}

func TestStartKeepsBackendPeerNamesOutOfNetworkErrors(t *testing.T) {
	for _, afterStart := range []bool{false, true} {
		dir := filepath.Join(t.TempDir(), "state")
		b := fake.New("podman")
		id := createTestSandbox(t, dir, b)
		got := sandboxCLI(t, dir, privateNetworkReport{b, afterStart}, "", "start", "demo", "--output", "json")
		if got.exitCode != 1 || got.stdout != "" || strings.Contains(got.stderr, "private-peer-name") ||
			!strings.Contains(got.stderr, "network check failed") || !strings.Contains(got.stderr, "gateway") {
			t.Errorf("network failure afterStart=%t: %+v", afterStart, got)
		}
		if status, err := b.Status(t.Context(), id); err != nil || status.Running {
			t.Errorf("sandbox after network failure afterStart=%t: %+v, %v", afterStart, status, err)
		}
	}
}

func TestDeleteChecksExistingReferenceBeforePreviewOrPrompt(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := fake.New("podman")
	id := createTestSandbox(t, dir, b)
	ref := filepath.Join(dir, "volume-reference.demo.podman."+string(id)+".json")
	if err := os.WriteFile(ref, []byte("keep this file"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, adapter := range []backend.Backend{b, nil} {
		for _, args := range [][]string{{"delete", "demo"}, {"delete", "demo", "--dry-run"}, {"delete", "demo", "--dry-run", "--output", "json"}} {
			got := sandboxCLI(t, dir, adapter, "yes\n", args...)
			msg := got.stdout + got.stderr
			want := 0
			if len(args) == 2 {
				want = 1
			}
			if adapter == nil && !strings.Contains(msg, "Leave the sandbox record in place") {
				t.Errorf("conflicting files need separate instructions: %s", msg)
			}
			if got.exitCode != want || strings.Contains(msg, "[y/N]") || !strings.Contains(msg, ref) || !strings.Contains(msg, "already exists") || (adapter == nil && !strings.Contains(msg, "unavailable in this build")) {
				t.Errorf("%v: %+v", args, got)
			}
		}
	}
	if got := sandboxCLI(t, dir, b, "", "delete", "demo", "--dry-run", "--volumes"); got.exitCode != 0 || strings.Contains(got.stdout, "Cannot run now") {
		t.Errorf("unrelated reference blocked --volumes: %+v", got)
	}
	if _, err := b.Status(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	archived := filepath.Join(filepath.Dir(dir), "saved.json")
	if err := os.Rename(ref, archived); err != nil {
		t.Fatal(err)
	}
	if got := sandboxCLI(t, dir, b, "yes\n", "delete", "demo"); got.exitCode != 0 {
		t.Fatal(got)
	}
	if data, err := os.ReadFile(archived); err != nil || string(data) != "keep this file" {
		t.Errorf("archive: %q, %v", data, err)
	}
	if data, err := os.ReadFile(ref); err != nil || !strings.Contains(string(data), string(id)) {
		t.Errorf("new reference: %q, %v", data, err)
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
		for _, action := range []string{"start", "stop"} {
			got := sandboxCLI(t, dir, nil, "", action, "pending")
			if got.exitCode != 1 || strings.Contains(got.stderr, "retry after resolving both blockers") ||
				!strings.Contains(got.stderr, "does not recognize") || !strings.Contains(got.stderr, "busy") ||
				!strings.Contains(got.stderr, path) || !strings.Contains(got.stderr, "trusted backup") {
				t.Errorf("%s lost local details: %+v", action, got)
			}
		}
		plain := sandboxCLI(t, dir, nil, "", "list")
		if plain.exitCode != 0 || !strings.Contains(plain.stdout, "lock busy, unrecognized backend") {
			t.Errorf("missing reason in text: %+v", plain)
		}
		report := sandboxCLI(t, dir, nil, "", "list", "--output", "json")
		if report.exitCode != 0 || !strings.Contains(report.stdout, `"status_reason":"adapter_unavailable"`) || !strings.Contains(report.stdout, `"status_detail":"busy"`) ||
			!strings.Contains(report.stdout, `"adapter_problem":"unrecognized_backend"`) {
			t.Errorf("missing reason in JSON: %+v", report)
		}
		preview := sandboxCLI(t, dir, nil, "", "delete", "pending", "--dry-run")
		if preview.exitCode != 0 || !strings.Contains(preview.stdout, "busy") || !strings.Contains(preview.stdout, path) ||
			!strings.Contains(preview.stdout, "trusted backup") || strings.Contains(preview.stdout, "move the record") {
			t.Errorf("unsafe recovery advice: %+v", preview)
		}
	}}
	if got := sandboxCLI(t, dir, creating, "", "create", "pending", "--backend", "podman"); got.exitCode != 0 {
		t.Fatal(got)
	}
}

func TestStartAndStopReportMissingAdapterWithoutWaitingForBusyLock(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	creating := inspectPendingCreate{Backend: fake.New("podman"), inspect: func() {
		for _, action := range []string{"start", "stop"} {
			got := sandboxCLI(t, dir, nil, "", action, "pending")
			if got.exitCode != 1 || !strings.Contains(got.stderr, "unavailable in this build") ||
				!strings.Contains(got.stderr, "busy") || strings.Contains(got.stderr, "10-second lock limit") {
				t.Errorf("%s should report both blockers without waiting: %+v", action, got)
			}
		}
	}}
	if got := sandboxCLI(t, dir, creating, "", "create", "pending", "--backend", "podman"); got.exitCode != 0 {
		t.Fatal(got)
	}
}

func TestDeleteStillSuggestsVolumeReferencesWhenRecordDisappearsDuringConfirmation(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := fake.New("podman")
	id := createTestSandbox(t, dir, b)
	root := newSandboxTestRoot(dir, map[string]backend.Backend{"podman": b})
	root.SetIn(&confirmAfterReplacement{answer: strings.NewReader("yes\n"), replace: func() {
		if got := sandboxCLI(t, dir, b, "yes\n", "delete", "demo"); got.exitCode != 0 {
			t.Fatal(got)
		}
	}})
	got := executeOn(root, []string{"delete", "demo", "--volumes"})
	if got.exitCode != 1 || !strings.Contains(got.stderr, "no sandbox named") || !strings.Contains(got.stderr, "prompt-jail list --volume-references") {
		t.Errorf("missing recovery steps after concurrent deletion: %+v", got)
	}
	if _, ok := b.VolumeName(id); !ok {
		t.Error("concurrent deletion removed the retained volumes")
	}
}

type transientMismatch struct {
	backend.Backend
	reported bool
}

func (b *transientMismatch) Status(ctx context.Context, id backend.ID) (backend.Status, error) {
	status, err := b.Backend.Status(ctx, id)
	if status.Running && !b.reported {
		b.reported = true
		status.Name = "unexpected"
	}
	return status, err
}

func TestStartStopsOnlyAfterCleanupConfirmsIdentityAgain(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := &transientMismatch{Backend: fake.New("podman")}
	id := createTestSandbox(t, dir, b)
	got := sandboxCLI(t, dir, b, "", "start", "demo")
	if got.exitCode != 1 || !strings.Contains(got.stderr, "identity mismatch") || !strings.Contains(got.stderr, "sandbox is stopped") {
		t.Errorf("expected failed startup and confirmed stop: %+v", got)
	}
	if status, err := b.Status(t.Context(), id); err != nil || status.Running {
		t.Errorf("sandbox left running after its identity was reconfirmed: %+v, %v", status, err)
	}
}

func TestDeleteRecoveryRequiresVerifiedIdentity(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	createTestSandbox(t, dir, fake.New("podman"))
	for _, args := range [][]string{{"delete", "--help"}, {"delete", "demo", "--dry-run"}, {"delete", "demo"}} {
		got := sandboxCLI(t, dir, nil, "", args...)
		msg := strings.Join(strings.Fields(got.stdout+got.stderr), " ")
		if !strings.Contains(msg, "cannot verify") || !strings.Contains(msg, "leave the sandbox record in place") || !strings.Contains(msg, "Manual recovery") || !strings.Contains(msg, "if you can read them") {
			t.Errorf("%v lacks manual recovery safeguards: %s", args, msg)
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

func TestUnrecognizedBackendRemainsVisibleWhenChecksCannotRun(t *testing.T) {
	for _, detail := range []string{sandbox.DetailBusy, sandbox.DetailLockError, sandbox.DetailCheckSkipped} {
		row := sandbox.Listed{
			Record: sandbox.Record{Name: "demo", Backend: "odd", ID: "first"},
			Status: sandbox.StatusUnknown, StatusReason: sandbox.ReasonStatusUnverified,
			StatusDetail: detail, AdapterProblem: sandbox.UnrecognizedBackend, StatusMessage: "Check unavailable.",
		}
		text := (sandboxListResult{Sandboxes: []sandbox.Listed{row}}).text()
		if !strings.Contains(text, "unrecognized backend") || !strings.Contains(text, "prompt-jail backend list") || !strings.Contains(text, "backend administrator") {
			t.Errorf("%s hid the unrecognized backend: %q", detail, text)
		}
	}
}

func TestDeleteDistinguishesActiveSandboxFromRetainedVolumes(t *testing.T) {
	for _, alreadyGone := range []bool{false, true} {
		for _, remove := range []bool{false, true} {
			dir := filepath.Join(t.TempDir(), "state")
			b := fake.New("podman")
			id := createTestSandbox(t, dir, b)
			if alreadyGone {
				if err := b.Delete(t.Context(), id, "demo", backend.DeleteOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			args := []string{"delete", "demo"}
			if remove {
				args = append(args, "--volumes")
			}
			got := sandboxCLI(t, dir, b, "yes\n", args...)
			if got.exitCode != 0 || strings.Contains(got.stdout, "Deleted sandbox demo") == alreadyGone ||
				strings.Contains(got.stdout, "Removed the record for sandbox demo") != alreadyGone ||
				strings.Contains(got.stdout, "Saved the volume labels") == remove ||
				strings.Contains(got.stdout, "Removed any volumes") != (remove && !alreadyGone) ||
				strings.Contains(got.stdout, "Removed the retained volumes") != (remove && alreadyGone) ||
				strings.Contains(got.stdout, "Kept the volumes.") || strings.Contains(got.stdout, "Removed its volumes.") {
				t.Errorf("alreadyGone=%t removeVolumes=%t: %+v", alreadyGone, remove, got)
			}
		}
	}
}

func TestDeleteReportsRemovingOnlyRetainedVolumesInJSON(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := fake.New("podman")
	id := createTestSandbox(t, dir, b)
	if err := b.Delete(t.Context(), id, "demo", backend.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	got := sandboxCLI(t, dir, b, "yes\n", "delete", "demo", "--volumes", "--output", "json")
	if got.exitCode != 0 || !strings.Contains(got.stdout, `"sandbox_deleted":false`) ||
		!strings.Contains(got.stdout, `"retained_volumes_removed":true`) || strings.Contains(got.stdout, "volume_reference") {
		t.Errorf("removing retained volumes: %+v", got)
	}
	if _, found := b.VolumeName(id); found {
		t.Error("volumes still present after delete --volumes")
	}
}

func TestStartHelpNamesPostStartVerification(t *testing.T) {
	got := execute([]string{"start", "--help"})
	help := strings.Join(strings.Fields(got.stdout), " ")
	if !strings.Contains(help, "identity check after startup fails") || !strings.Contains(help, "rechecks the identity") {
		t.Errorf("start help omits cleanup on failed identity verification: %s", help)
	}
}

type recordChangedDuringDelete struct {
	backend.Backend
	path string
}

func (b recordChangedDuringDelete) Delete(ctx context.Context, id backend.ID, name backend.SandboxName, opts backend.DeleteOptions) error {
	if err := b.Backend.Delete(ctx, id, name, opts); err != nil {
		return err
	}
	return os.WriteFile(b.path, []byte(`{"schema_version":1,"name":"demo","id":"replacement","backend":"podman"}`), 0600)
}

func TestDeleteLeavesARecordChangedDuringTheBackendCallAlone(t *testing.T) {
	for _, remove := range []bool{false, true} {
		dir := filepath.Join(t.TempDir(), "state")
		b := fake.New("podman")
		id := createTestSandbox(t, dir, b)
		path := filepath.Join(dir, "sandbox-demo.json")
		args := []string{"delete", "demo"}
		if remove {
			args = append(args, "--volumes")
		}
		got := sandboxCLI(t, dir, recordChangedDuringDelete{b, path}, "yes\n", args...)
		if got.exitCode != 1 || !strings.Contains(got.stderr, "record changed") || !strings.Contains(got.stderr, string(id)) || strings.Contains(got.stderr, "prompt-jail delete demo") {
			t.Errorf("unexpected result after concurrent record edit: %+v", got)
		}
		if data, err := os.ReadFile(path); err != nil || !strings.Contains(string(data), "replacement") {
			t.Errorf("modified record was lost: %s, %v", data, err)
		}
		if refs := sandboxCLI(t, dir, nil, "", "list", "--volume-references", "--output", "json"); refs.stdout != "{\"volume_references\":[]}\n" {
			t.Errorf("incorrectly archived a different record: %+v", refs)
		}
	}
}

func TestBusyListingAlsoReportsMissingAdapter(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := fake.New("podman")
	creating := inspectPendingCreate{Backend: b, inspect: func() {
		text := sandboxCLI(t, dir, nil, "", "list")
		if text.exitCode != 0 || !strings.Contains(text.stdout, "lock busy, adapter unavailable") {
			t.Errorf("text hid a blocker: %+v", text)
		}
		for _, adapter := range []backend.Backend{nil, b} {
			missing := adapter == nil
			reason := `"status_reason":"status_unverified"`
			if missing {
				reason = `"status_reason":"adapter_unavailable"`
			}
			got := sandboxCLI(t, dir, adapter, "", "list", "--output", "json")
			if got.exitCode != 0 || !strings.Contains(got.stdout, reason) ||
				!strings.Contains(got.stdout, `"status_detail":"busy"`) || strings.Contains(got.stdout, `"adapter_problem":"missing"`) != missing {
				t.Errorf("missing=%t: %+v", missing, got)
			}
		}
	}}
	if got := sandboxCLI(t, dir, creating, "", "create", "pending", "--backend", "podman"); got.exitCode != 0 {
		t.Fatal(got)
	}
}

func TestDeleteRetryRequiresBothLabels(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	createTestSandbox(t, dir, fake.New("podman"))
	for _, opts := range [][]string{nil, {"--volumes"}, {"--dry-run"}, {"--dry-run", "--volumes"}} {
		args := append([]string{"delete", "demo"}, opts...)
		got := sandboxCLI(t, dir, nil, "", args...)
		msg := got.stdout + got.stderr
		if !strings.Contains(msg, `"prompt-jail delete demo --volumes" once an adapter is available and both labels match.`) {
			t.Errorf("%v lacks the identity condition: %s", args, msg)
		}
	}
}

func TestFailedListReportsStayPlainText(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"sandbox-demo.json", "volume-reference.demo.podman.original.json"} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte("{"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"list"}, {"list", "--volume-references"}} {
		plain := sandboxCLI(t, dir, nil, "", args...)
		got := sandboxCLI(t, dir, nil, "", append(args, "--output", "json")...)
		if got != plain || got.exitCode != 1 || got.stdout != "" || !strings.Contains(got.stderr, "[no_readable_records]") || !strings.Contains(got.stderr, "Damaged") {
			t.Errorf("%v: expected the same plain error in both formats, got %+v", args, got)
		}
	}
}

func TestBusyListingAlsoReportsInvalidRegistration(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	creating := inspectPendingCreate{Backend: fake.New("podman"), inspect: func() {
		run := func(args ...string) execution {
			return executeOn(newSandboxTestRoot(dir, map[string]backend.Backend{"podman": fake.New("wrong")}), args)
		}
		got := run("list", "--output", "json")
		for _, field := range []string{`"status_reason":"adapter_unavailable"`, `"status_detail":"busy"`, `"adapter_problem":"invalid_registration"`} {
			if got.exitCode != 0 || !strings.Contains(got.stdout, field) {
				t.Errorf("missing %s: %+v", field, got)
			}
		}
		if text := run("list"); !strings.Contains(text.stdout, "lock busy, invalid adapter registration") {
			t.Errorf("hidden registration error: %+v", text)
		}
	}}
	if got := sandboxCLI(t, dir, creating, "", "create", "pending", "--backend", "podman"); got.exitCode != 0 {
		t.Fatal(got)
	}
}

func TestChangeHelpExplainsAdapterRequirementFirst(t *testing.T) {
	for _, action := range []string{"create", "start", "stop", "delete"} {
		got := execute([]string{action, "--help"})
		if got.exitCode != 0 || !strings.HasPrefix(got.stdout, "Without an adapter for the backend, only a dry run is available.") {
			t.Errorf("%s help does not explain the adapter requirement: %+v", action, got)
		}
	}
}
