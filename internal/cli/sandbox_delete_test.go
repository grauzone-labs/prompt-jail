package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
	"github.com/grauzone-labs/prompt-jail/internal/backend/fake"
	"github.com/grauzone-labs/prompt-jail/internal/sandbox"
)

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

func TestDeleteWithoutAnAdapterExplainsHowToKeepVolumeLabels(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	createTestSandbox(t, dir, fake.New("podman"))
	got := sandboxCLI(t, dir, nil, "", "delete", "demo")
	if got.exitCode != 1 || !strings.Contains(got.stderr, "prompt-jail delete --help") || strings.Contains(got.stderr, "--volumes") || !strings.Contains(got.stderr, "no volume reference") {
		t.Errorf("missing archive warning: %+v", got)
	}
	if strings.Count(got.stderr, "Keep the record") != 1 || strings.Contains(got.stderr, "Do not move the record") {
		t.Errorf("give the instruction to keep the record once: %s", got.stderr)
	}
	manual := strings.Index(got.stderr, "Manual recovery")
	labels := strings.Index(got.stderr, "match both backend labels to this record")
	move := strings.Index(got.stderr, "move the record only after confirming the sandbox is gone")
	if manual < 0 || labels <= manual || move <= labels {
		t.Errorf("manual recovery must verify both labels and confirm the sandbox is gone before moving the record: %s", got.stderr)
	}
	// The length of the state directory is independent of the advice.
	for line := range strings.SplitSeq(strings.ReplaceAll(got.stderr, dir, "<state>"), "\n") {
		manualStep := strings.Contains(line, "Manual recovery") || strings.Contains(line, "move the record") || strings.Contains(line, "both backend labels")
		if len(line) > 180 || (manualStep && len(line) > 80) {
			t.Errorf("long recovery step: %s", line)
		}
	}
}

func TestDeleteWithoutAdapterOffersRetryBeforeManualRecovery(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	createTestSandbox(t, dir, fake.New("podman"))
	for _, args := range [][]string{{"delete", "demo"}, {"delete", "demo", "--dry-run"}, {"delete", "demo", "--dry-run", "--output", "json"}} {
		got := sandboxCLI(t, dir, nil, "", args...)
		msg := got.stdout + got.stderr
		retry := strings.Index(msg, "Keep the record")
		lookup := strings.Index(msg, "Look up identifier")
		manual := strings.Index(msg, "Manual recovery")
		if retry < 0 || lookup <= retry || manual <= lookup || strings.Count(msg, "ask the backend administrator for the label keys") != 1 || strings.Contains(msg, "--volumes") ||
			!strings.Contains(msg, "prompt-jail delete --help") || !strings.Contains(msg, "no volume reference") {
			t.Errorf("incomplete advice: %+v", got)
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

func TestDeletePreviewWithDamagedRecordShowsRequestedVolumeOption(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sandbox-bad.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"delete", "bad", "--dry-run"}, "keep volumes by default"},
		{[]string{"delete", "bad", "--dry-run", "--volumes"}, "volume removal requested"},
	} {
		got := sandboxCLI(t, dir, nil, "", tc.args...)
		first, _, _ := strings.Cut(got.stdout, "\n")
		if got.exitCode != 0 || !strings.Contains(first, tc.want) || strings.Contains(first, "its volumes") ||
			!strings.Contains(got.stdout, "Cannot run now") || !strings.Contains(got.stdout, "Damaged record") {
			t.Errorf("%v: want the requested option and the blocker, got %+v", tc.args, got)
		}
	}
}

func TestDamagedVolumeReferencesShareOnlyLabelRecoverySteps(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := fake.New("podman")
	createTestSandbox(t, dir, b)
	if got := sandboxCLI(t, dir, b, "yes\n", "delete", "demo"); got.exitCode != 0 {
		t.Fatal(got)
	}
	for _, name := range []string{"bad", "broken"} {
		path := filepath.Join(dir, "volume-reference."+name+".podman.original.json")
		if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, format := range []string{"text", "json"} {
		got := sandboxCLI(t, dir, nil, "", "list", "--volume-references", "--output", format)
		if got.exitCode != 0 || strings.Count(got.stdout, "Check both labels in the restored reference") != 1 ||
			strings.Count(got.stdout, "Without a trusted backup") != 1 || !strings.Contains(got.stdout, "no longer need its labels") ||
			strings.Contains(got.stdout, "move the damaged record") || strings.Contains(got.stdout, "no volume reference") {
			t.Errorf("want only volume reference recovery in %s: %+v", format, got)
		}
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
			if args[len(args)-1] == "json" {
				var plan lifecycleResult
				if err := json.Unmarshal([]byte(got.stdout), &plan); err != nil {
					t.Fatal(err)
				}
				msg = plan.BlockReason + " " + strings.Join(plan.BlockDetails, " ")
			}
			if adapter == nil && !strings.Contains(msg, fmt.Sprintf("Keep the record at %q", filepath.Join(dir, "sandbox-demo.json"))) {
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
	if got.exitCode != 1 || !strings.Contains(got.stderr, "No sandbox named") || !strings.Contains(got.stderr, "prompt-jail list --volume-references") {
		t.Errorf("missing recovery steps after concurrent deletion: %+v", got)
	}
	if _, ok := b.VolumeName(id); !ok {
		t.Error("concurrent deletion removed the retained volumes")
	}
}

func TestDeleteRecoveryRequiresVerifiedIdentity(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	createTestSandbox(t, dir, fake.New("podman"))
	for _, args := range [][]string{{"delete", "--help"}, {"delete", "demo", "--dry-run"}, {"delete", "demo"}} {
		got := sandboxCLI(t, dir, nil, "", args...)
		msg := strings.Join(strings.Fields(got.stdout+got.stderr), " ")
		if args[1] == "--help" {
			for _, phrase := range []string{
				"Manual recovery requires a verified sandbox identity",
				"plan to retry", "cannot verify", "leave the sandbox record in place",
				"Shared folders stay in place", "retained volumes", "backend administrator",
				"no volume reference", "cannot target those volumes",
			} {
				if !strings.Contains(msg, phrase) {
					t.Errorf("missing manual recovery safeguard %q: %s", phrase, msg)
				}
			}
			remaining := msg
			for _, step := range []string{
				"Wait for changes to finish", "Save the name, identifier and backend",
				"name and identifier labels", "Verify that the sandbox is gone", "Only then move the record",
			} {
				_, after, found := strings.Cut(remaining, step)
				if !found {
					t.Fatalf("missing or out-of-order manual recovery step %q: %s", step, msg)
				}
				remaining = after
			}
		} else if !strings.Contains(msg, "Keep the record") || !strings.Contains(msg, "both labels match") || !strings.Contains(msg, "prompt-jail delete --help") || strings.Contains(msg, "Only then move") {
			t.Errorf("%v should lead with safe retry and direct manual steps to help: %s", args, msg)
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
				strings.Contains(got.stdout, "Saved the label values") == remove ||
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

func TestDeleteRetryRequiresBothLabels(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	createTestSandbox(t, dir, fake.New("podman"))
	for _, opts := range [][]string{nil, {"--volumes"}, {"--dry-run"}, {"--dry-run", "--volumes"}} {
		args := append([]string{"delete", "demo"}, opts...)
		got := sandboxCLI(t, dir, nil, "", args...)
		msg := got.stdout + got.stderr
		retry := "prompt-jail delete demo"
		if slices.Contains(opts, "--volumes") {
			retry += " --volumes"
		}
		if !strings.Contains(msg, fmt.Sprintf("%q %s", retry, adapterHints[sandbox.MissingAdapter].retryWhen)) {
			t.Errorf("%v lacks the identity condition: %s", args, msg)
		}
	}
}

func TestBusyDeleteWithVolumesKeepsTheRecordForRetry(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	creating := inspectPendingCreate{Backend: fake.New("podman"), inspect: func() {
		checkBusyAdapterRefusal(t, dir, sandbox.MissingAdapter, "delete", "pending", "--volumes")
	}}
	if got := sandboxCLI(t, dir, creating, "", "create", "pending", "--backend", "podman"); got.exitCode != 0 {
		t.Fatal(got)
	}
}
