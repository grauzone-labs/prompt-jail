package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
	"github.com/grauzone-labs/prompt-jail/internal/backend/fake"
	"github.com/grauzone-labs/prompt-jail/internal/sandbox"
)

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

func TestCreateNameConflictPreservesTheOriginalRecord(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := fake.New("podman")
	createTestSandbox(t, dir, b)
	before := sandboxCLI(t, dir, b, "", "list", "--output", "json")
	got := sandboxCLI(t, dir, b, "", "create", "demo", "--backend", "podman")
	if got.exitCode != 1 || got.stdout != "" || !strings.Contains(got.stderr, `Sandbox name "demo" is already reserved.`) ||
		!strings.Contains(got.stderr, "sandbox-demo.json") || !strings.HasSuffix(got.stderr, "\n  No new record was created.\n") {
		t.Errorf("duplicate create: %+v", got)
	}
	after := sandboxCLI(t, dir, b, "", "list", "--output", "json")
	if before.exitCode != 0 || before != after {
		t.Errorf("listing changed after duplicate create: %+v vs %+v", before, after)
	}
}

func blockedCreation(t *testing.T) error {
	t.Helper()
	l := sandbox.Lifecycle{Dir: filepath.Join(t.TempDir(), "state")}
	b := fake.New("podman")
	l.Adapters.Register(b.Declaration(), nil)
	_, err := l.Create(t.Context(), "demo", "podman")
	if err == nil {
		t.Fatal("create without an adapter succeeded")
	}
	return err
}

func TestWrappedCreateFailurePreservesTheBlockerAndRecordOutcome(t *testing.T) {
	err := blockedCreation(t)
	result := lifecycleResult{Action: createAction, Record: sandbox.Record{Name: "demo"}}
	var stderr strings.Builder
	printError(&stderr, result.failure(fmt.Errorf("request failed: %w", err)))
	if !strings.Contains(stderr.String(), "\n  The adapter for backend") || !strings.HasSuffix(stderr.String(), "\n  No new record was created.\n") {
		t.Errorf("missing details for wrapped adapter failure: %s", stderr.String())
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

type failedCreate struct {
	backend.Backend
	cause   error
	partial bool
}

func (b failedCreate) Create(ctx context.Context, request backend.SandboxRequest) error {
	if b.partial {
		if err := b.Backend.Create(ctx, request); err != nil {
			return err
		}
	}
	// A nested failure in the backend must not be mistaken for a local
	// check that blocked creation before the record was written.
	return fmt.Errorf("private backend failure: %w", b.cause)
}

func (b failedCreate) Delete(ctx context.Context, id backend.ID, expected backend.SandboxName, options backend.DeleteOptions) error {
	if b.partial {
		return errors.New("test backend could not finish deleting the sandbox")
	}
	return b.Backend.Delete(ctx, id, expected, options)
}

func TestRetryAfterRollbackUsesAFreshIdentifier(t *testing.T) {
	for _, cause := range []error{backend.ErrExists, errors.New("backend create failed")} {
		dir := filepath.Join(t.TempDir(), "state")
		adapter := fake.New("podman")
		first := &recordCreate{Backend: failedCreate{Backend: adapter, cause: cause}}
		got := sandboxCLI(t, dir, first, "", "create", "demo", "--backend", "podman")
		if got.exitCode != 1 || got.stdout != "" || !strings.Contains(got.stderr, "new identifier") ||
			strings.Contains(got.stderr, "private backend failure") {
			t.Errorf("retry after %v: %+v", cause, got)
		}
		if retry := createTestSandbox(t, dir, adapter); first.id == "" || retry == first.id {
			t.Errorf("create after %v: first identifier %q, retry %q", cause, first.id, retry)
		}
	}
}

func TestFailedCreateKeepsTheRecordOnlyWhenBackendCleanupIsNeeded(t *testing.T) {
	for _, partial := range []bool{false, true} {
		t.Run(fmt.Sprintf("part remains %t", partial), func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "state")
			adapter := fake.New("podman")
			broken := failedCreate{Backend: adapter, cause: blockedCreation(t), partial: partial}
			failed := sandboxCLI(t, dir, broken, "", "create", "demo", "--backend", "podman")
			if failed.exitCode != 1 || failed.stdout != "" || strings.Contains(failed.stderr, "No new record") {
				t.Fatalf("failed create = %+v", failed)
			}
			listed := sandboxCLI(t, dir, adapter, "", "list")
			if listed.exitCode != 0 || strings.Contains(listed.stdout, "demo") != partial {
				t.Fatalf("list after failure = %+v, want record present %t", listed, partial)
			}
			if partial {
				if !strings.Contains(failed.stderr, "The record was kept") ||
					!strings.Contains(failed.stderr, "prompt-jail delete demo --volumes") {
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

func TestCreatePreviewReportsBusyReservedName(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := fake.New("podman")
	creating := inspectPendingCreate{Backend: b, inspect: func() {
		for _, tc := range []struct {
			adapter backend.Backend
			codes   string
		}{
			{b, `["name_conflict","busy"]`},
			{nil, `["adapter_unavailable","name_conflict","busy"]`},
		} {
			got := sandboxCLI(t, dir, tc.adapter, "", "create", "pending", "--backend", "podman", "--dry-run", "--output", "json")
			if strings.Contains(got.stdout, `"id":`) || strings.Contains(got.stdout, "Look up identifier") || strings.Contains(got.stdout, "identifier may be out of date") {
				t.Errorf("a name conflict does not identify a sandbox: %s", got.stdout)
			}
			if got.exitCode != 0 || !strings.Contains(got.stdout, `"block_codes":`+tc.codes) || !strings.Contains(got.stdout, "is busy") {
				t.Errorf("preview: %+v", got)
			}
		}
		got := sandboxCLI(t, dir, nil, "", "create", "pending", "--backend", "podman")
		if got.exitCode != 1 || strings.Contains(got.stderr, "--dry-run") || !strings.Contains(got.stderr, "is busy") || !strings.Contains(got.stderr, "reserved") || !strings.Contains(got.stderr, "unavailable") {
			t.Errorf("blocked create: %+v", got)
		}
	}}
	if got := sandboxCLI(t, dir, creating, "", "create", "pending", "--backend", "podman"); got.exitCode != 0 {
		t.Fatal(got)
	}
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
			!strings.Contains(preview.stdout, "both labels match") || !strings.Contains(preview.stdout, "for a later retry") || !strings.Contains(preview.stdout, "delete --help") ||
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
			if got.exitCode != want || !strings.Contains(got.stdout+got.stderr, "busy") || strings.Contains(got.stderr, ": The lock") || strings.Contains(got.stderr, "[y/N]") {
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

func TestCreatePreviewMentionsOnlyMatchingSavedLabels(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := fake.New("podman")
	createTestSandbox(t, dir, b)
	if got := sandboxCLI(t, dir, b, "yes\n", "delete", "demo"); got.exitCode != 0 {
		t.Fatal(got)
	}
	if err := os.WriteFile(filepath.Join(dir, "volume-reference.good.podman.saved.json"), []byte(`{"schema_version":1,"name":"good","id":"saved","backend":"podman"}`), 0600); err != nil {
		t.Fatal(err)
	}
	// A malformed filename may match the glob for a shorter name.
	if err := os.WriteFile(filepath.Join(dir, "volume-reference.dem.extra.podman.saved.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"demo2", "demo"} {
		if err := os.WriteFile(filepath.Join(dir, "volume-reference."+name+".podman.invalid.json"), []byte("{"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name                 string
		readable, unreadable bool
	}{
		{name: "demo", readable: true, unreadable: true},
		{name: "dem"}, // A prefix alone must not trigger the lookup hint.
		{name: "demo2", unreadable: true},
		{name: "good", readable: true},
	} {
		for _, format := range []string{"text", "json"} {
			got := sandboxCLI(t, dir, b, "", "create", tc.name, "--backend", "podman", "--dry-run", "--output", format)
			readable, unreadable := "Found saved label values", "Could not read"
			if format == "json" {
				readable, unreadable = `"has_volume_references":true`, `"has_unreadable_volume_references":true`
				var preview struct {
					Advice string `json:"volume_reference_advice"`
				}
				if err := json.Unmarshal([]byte(got.stdout), &preview); err != nil ||
					strings.Contains(preview.Advice, "prompt-jail list --volume-references") != (tc.readable || tc.unreadable) {
					t.Errorf("preview %s: unexpected reference advice: %s (%v)", tc.name, got.stdout, err)
				}
			} else {
				wantLookups := 0
				if tc.readable || tc.unreadable {
					wantLookups = 1
				}
				if count := strings.Count(got.stdout, "prompt-jail list --volume-references"); count != wantLookups {
					t.Errorf("preview %s: got %d lookup steps, want %d: %s", tc.name, count, wantLookups, got.stdout)
				}
			}
			if got.exitCode != 0 || strings.Contains(got.stdout, readable) != tc.readable ||
				strings.Contains(got.stdout, unreadable) != tc.unreadable ||
				strings.Contains(got.stdout, "block_codes") || strings.Contains(got.stdout, "Cannot run now") {
				t.Errorf("preview %s: %+v", tc.name, got)
			}
		}
	}
	createTestSandbox(t, dir, b)
	got := sandboxCLI(t, dir, b, "", "create", "demo", "--backend", "podman", "--dry-run")
	if got.exitCode != 0 || !strings.Contains(got.stdout, "\n\nFound saved label values") ||
		!strings.Contains(got.stdout, "already reserved") || strings.Contains(got.stdout, "do not reserve") ||
		strings.Index(got.stdout, "already reserved") > strings.Index(got.stdout, "Found saved label values") {
		t.Errorf("distinguish the saved labels from the active name conflict: %+v", got)
	}
}

func TestCreateReportsReferencesWhenReusingAName(t *testing.T) {
	for _, format := range []string{"text", "json"} {
		dir := filepath.Join(t.TempDir(), "state")
		b := fake.New("podman")
		previous := createTestSandbox(t, dir, b)
		if got := sandboxCLI(t, dir, b, "yes\n", "delete", "demo"); got.exitCode != 0 {
			t.Fatal(got)
		}
		if err := os.WriteFile(filepath.Join(dir, "volume-reference.demo.podman.damaged.json"), []byte("{"), 0600); err != nil {
			t.Fatal(err)
		}
		for _, adapter := range []backend.Backend{nil, failedCreate{Backend: b, cause: errors.New("creation failed")}} {
			refused := sandboxCLI(t, dir, adapter, "", "create", "demo", "--backend", "podman", "--output", format)
			if adapter == nil && (strings.Index(refused.stderr, "No new record") < 0 ||
				strings.Index(refused.stderr, "No new record") > strings.Index(refused.stderr, "Found saved label values")) {
				t.Errorf("creation outcome should precede reference advice: %s", refused.stderr)
			}
			if refused.exitCode != 1 || refused.stdout != "" || !strings.Contains(refused.stderr, "Found saved label values") ||
				!strings.Contains(refused.stderr, "Could not read") || strings.Count(refused.stderr, "prompt-jail list --volume-references") != 1 {
				t.Errorf("missing reference hints on failure: %+v", refused)
			}
		}
		got := sandboxCLI(t, dir, b, "", "create", "demo", "--backend", "podman", "--output", format)
		if got.exitCode != 0 || got.stderr != "" {
			t.Fatalf("reusing demo: %+v", got)
		}
		if format == "json" {
			var result struct {
				ID                            backend.ID `json:"id"`
				DryRun                        bool       `json:"dry_run"`
				HasVolumeReferences           bool       `json:"has_volume_references"`
				HasUnreadableVolumeReferences bool       `json:"has_unreadable_volume_references"`
				Advice                        string     `json:"volume_reference_advice"`
			}
			if err := json.Unmarshal([]byte(got.stdout), &result); err != nil || result.DryRun || result.ID == "" || result.ID == previous ||
				!result.HasVolumeReferences || !result.HasUnreadableVolumeReferences || !strings.Contains(result.Advice, "prompt-jail list --volume-references") {
				t.Errorf("missing labels on completed create: %s, %v", got.stdout, err)
			}
		} else if !strings.Contains(got.stdout, "Created stopped sandbox") || !strings.Contains(got.stdout, "Found saved label values") ||
			!strings.Contains(got.stdout, "Could not read") || strings.Count(got.stdout, "prompt-jail list --volume-references") != 1 {
			t.Errorf("missing labels or lookup step: %s", got.stdout)
		}
		if name, ok := b.VolumeName(previous); !ok || name != "demo" {
			t.Error("reusing a name affected the earlier sandbox's volumes")
		}
	}
}
