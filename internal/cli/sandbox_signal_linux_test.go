package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
	"github.com/grauzone-labs/prompt-jail/internal/backend/fake"
)

func TestHangupDuringCreateRollsBackTheSandbox(t *testing.T) {
	if !runHangupChild(t, "PROMPT_JAIL_TEST_CREATE_HANGUP", "checked hangup cleanup") {
		return
	}

	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	createTestSandbox(t, dir, adapter)
	if deleted := sandboxCLI(t, dir, adapter, "yes\n", "delete", "demo"); deleted.exitCode != 0 {
		t.Fatal(deleted)
	}
	interrupted := &recordCreate{Backend: hangupAfterCreate{adapter}}
	failed := sandboxCLI(t, dir, interrupted, "", "create", "demo", "--backend", "podman")
	if failed.exitCode != 1 || strings.Contains(failed.stderr, "context canceled") || !strings.Contains(failed.stderr, "cancelled") ||
		!strings.Contains(failed.stderr, "Rolled back this creation attempt") || interrupted.id == "" {
		t.Fatalf("create after hangup = %+v, want cancellation after calling the backend", failed)
	}
	if !strings.Contains(failed.stderr, "Found saved label values") || strings.Count(failed.stderr, "prompt-jail list --volume-references") != 1 {
		t.Errorf("missing reference lookup after hangup: %s", failed.stderr)
	}
	if _, present := adapter.VolumeName(interrupted.id); present {
		t.Fatalf("volume for %s survived the rollback", interrupted.id)
	}
	listed := sandboxCLI(t, dir, adapter, "", "list", "--output", "json")
	if listed != (execution{stdout: "{\"sandboxes\":[]}\n"}) {
		t.Fatalf("list after hangup = %+v, want no records", listed)
	}
	fmt.Println("checked hangup cleanup")
}

type hangupAfterCreate struct{ backend.Backend }

func (b hangupAfterCreate) Create(ctx context.Context, request backend.SandboxRequest) error {
	if err := b.Backend.Create(ctx, request); err != nil {
		return err
	}
	return requestHangup(ctx)
}

func requestHangup(ctx context.Context) error {
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Second):
		return fmt.Errorf("SIGHUP did not cancel the backend request")
	}
}

func TestHangupDuringStartStopAndDeleteLeavesTheRecord(t *testing.T) {
	if !runHangupChild(t, "PROMPT_JAIL_TEST_CHANGE_HANGUP", "checked hangup recovery") {
		return
	}

	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	id := createTestSandbox(t, dir, adapter)
	if got := sandboxCLI(t, dir, adapter, "", "start", "demo"); got.exitCode != 0 {
		t.Fatalf("start = %+v", got)
	}
	for _, command := range []string{"start", "stop", "delete"} {
		var interrupted backend.Backend = hangupBeforeChange{adapter}
		if command == "start" {
			interrupted = hangupOnStart{adapter}
		}
		got := sandboxCLI(t, dir, interrupted, "yes\n", command, "demo")
		if command == "start" && !strings.Contains(got.stderr, "the sandbox is stopped") {
			t.Errorf("want the cleanup outcome: %q", got.stderr)
		}
		if command != "start" && !strings.Contains(got.stderr, "prompt-jail list") {
			t.Errorf("want recovery after interruption: %q", got.stderr)
		}
		if got.exitCode != 1 || strings.Contains(got.stderr, "context canceled") || !strings.Contains(got.stderr, "cancelled") {
			t.Errorf("%s after hangup = %+v, want cancellation", command, got)
		}
		listed := sandboxCLI(t, dir, adapter, "", "list", "--output", "json")
		if listed.exitCode != 0 || !strings.Contains(listed.stdout, string(id)) {
			t.Errorf("list after hangup = %+v, want the record kept for retry", listed)
		}
	}
	if deleted := sandboxCLI(t, dir, adapter, "yes\n", "delete", "demo", "--volumes"); deleted.exitCode != 0 {
		t.Fatalf("delete retry = %+v", deleted)
	}
	fmt.Println("checked hangup recovery")
}

type hangupBeforeChange struct{ backend.Backend }

type hangupOnStart struct{ backend.Backend }

func (b hangupOnStart) Start(ctx context.Context, _ backend.ID, _ backend.SandboxName) error {
	return requestHangup(ctx)
}
func (b hangupBeforeChange) Stop(ctx context.Context, _ backend.ID, _ backend.SandboxName) error {
	return requestHangup(ctx)
}

func (b hangupBeforeChange) Delete(ctx context.Context, _ backend.ID, _ backend.SandboxName, _ backend.DeleteOptions) error {
	return requestHangup(ctx)
}

// runHangupChild isolates the signal test from its parent package runner.
// It returns true in the child, where the lifecycle operation is exercised.
func runHangupChild(t *testing.T, childSignalTest, marker string) bool {
	t.Helper()
	if os.Getenv(childSignalTest) != "" {
		return true
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+t.Name()+"$")
	cmd.Env = append(os.Environ(), childSignalTest+"=1")
	if output, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(output), marker) {
		t.Fatalf("check hangup recovery in child: %v\n%s", err, output)
	}
	return false
}

type hangupOnStatus struct {
	backend.Backend
	interruptID backend.ID
}

func (b hangupOnStatus) Status(ctx context.Context, id backend.ID) (backend.Status, error) {
	if id != b.interruptID {
		return b.Backend.Status(ctx, id)
	}
	return backend.Status{}, requestHangup(ctx)
}

func TestHangupDuringListReportsCancellation(t *testing.T) {
	if !runHangupChild(t, "PROMPT_JAIL_TEST_LIST_HANGUP", "checked list interruption") {
		return
	}
	dir := filepath.Join(t.TempDir(), "state")
	b := fake.New("podman")
	id := createTestSandbox(t, dir, b)
	if got := sandboxCLI(t, dir, b, "", "create", "before", "--backend", "podman"); got.exitCode != 0 {
		t.Fatal(got)
	}
	// This backend is known but has no adapter. Cancellation skips its lock check.
	if got := sandboxCLI(t, dir, fake.New("proxmox"), "", "create", "later", "--backend", "proxmox"); got.exitCode != 0 {
		t.Fatal(got)
	}
	for _, format := range []string{"text", "json"} {
		got := sandboxCLI(t, dir, hangupOnStatus{b, id}, "", "list", "--output", format)
		if got.exitCode != 1 || got.stdout != "" || !strings.Contains(got.stderr, "prompt-jail: [list_cancelled]") ||
			!strings.Contains(got.stderr, "before") || !strings.Contains(got.stderr, "stopped") ||
			!strings.Contains(got.stderr, "demo") || !strings.Contains(got.stderr, "missing adapter, check skipped") ||
			strings.Contains(got.stderr, `"sandboxes":`) {
			t.Errorf("missing plain-text partial results after cancellation with %s: %+v", format, got)
		}
	}
	fmt.Println("checked list interruption")
}
