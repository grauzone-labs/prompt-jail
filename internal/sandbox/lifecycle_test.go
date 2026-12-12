package sandbox_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
	"github.com/grauzone-labs/prompt-jail/internal/backend/fake"
	"github.com/grauzone-labs/prompt-jail/internal/sandbox"
)

type cancelsAfterStart struct {
	backend.Backend
	cancel context.CancelFunc
}

func (b cancelsAfterStart) Start(ctx context.Context, id backend.ID, expected backend.SandboxName) error {
	if err := b.Backend.Start(ctx, id, expected); err != nil {
		return err
	}
	b.cancel()
	return nil
}

func testAdapters(b backend.Backend) sandbox.Adapters {
	var adapters sandbox.Adapters
	adapters.Register(b.Declaration(), b)
	return adapters
}

func TestCancelledStartStopsTheSandboxWithAFreshContext(t *testing.T) {
	adapter := fake.New("podman")
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	lifecycle := sandbox.Lifecycle{
		Dir:      filepath.Join(t.TempDir(), "state"),
		Adapters: testAdapters(cancelsAfterStart{adapter, cancel}),
	}
	record, err := lifecycle.Create(t.Context(), "demo", "podman")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lifecycle.Start(ctx, record.Name); !errors.Is(err, context.Canceled) {
		t.Fatalf("start = %v, want context cancellation", err)
	}
	status, err := adapter.Status(t.Context(), record.ID)
	if err != nil || status.Running {
		t.Errorf("sandbox after cancelled start = %+v, %v, want stopped", status, err)
	}
}

func TestUnsupportedCreateLeavesNoStateDirectory(t *testing.T) {
	if runtime.GOOS == "linux" || runtime.GOOS == "windows" {
		t.Skip("lifecycle changes are supported on this operating system")
	}
	lifecycle := sandbox.Lifecycle{
		Dir:      filepath.Join(t.TempDir(), "state"),
		Adapters: testAdapters(fake.New("podman")),
	}
	if _, err := lifecycle.Create(t.Context(), "demo", "podman"); err == nil {
		t.Fatal("create should refuse an unsupported operating system")
	}
	if _, err := os.Stat(lifecycle.Dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("refused create touched the state directory: %v", err)
	}
}

type replacementDuringCancel struct{ cancelsAfterStart }

func (b replacementDuringCancel) Status(ctx context.Context, id backend.ID) (backend.Status, error) {
	status, err := b.Backend.Status(ctx, id)
	if status.Running {
		status.Name = "replacement"
	}
	return status, err
}

func TestCancelledStartDoesNotStopAReplacement(t *testing.T) {
	adapter := fake.New("podman")
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	lifecycle := sandbox.Lifecycle{
		Dir:      filepath.Join(t.TempDir(), "state"),
		Adapters: testAdapters(replacementDuringCancel{cancelsAfterStart{adapter, cancel}}),
	}
	record, err := lifecycle.Create(t.Context(), "demo", "podman")
	if err != nil {
		t.Fatal(err)
	}
	_, err = lifecycle.Start(ctx, record.Name)
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "identity mismatch") {
		t.Fatalf("start = %v, want cancellation and identity mismatch", err)
	}
	status, err := adapter.Status(t.Context(), record.ID)
	if err != nil || !status.Running {
		t.Errorf("replacement after cancellation = %+v, %v, want still running", status, err)
	}
}

type slowStatus struct{ backend.Backend }

func (b slowStatus) Status(ctx context.Context, id backend.ID) (backend.Status, error) {
	if id == "first" {
		<-ctx.Done()
		return backend.Status{}, ctx.Err()
	}
	return backend.Status{ID: id, Name: "second"}, nil
}

func TestListContinuesAfterStatusTimeout(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"first", "second"} {
		body := `{"schema_version":1,"id":"` + name + `","name":"` + name + `","backend":"podman"}`
		if err := os.WriteFile(filepath.Join(dir, "sandbox-"+name+".json"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	lifecycle := sandbox.Lifecycle{Dir: dir, Adapters: testAdapters(slowStatus{fake.New("podman")})}
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		listing, err := lifecycle.List(t.Context())
		if err != nil || time.Since(start) != 5*time.Second || len(listing.Sandboxes) != 2 ||
			listing.Sandboxes[0].StatusMessage != "The status check timed out." || listing.Sandboxes[1].Status != sandbox.StatusStopped {
			t.Fatalf("list after %v: %+v, %v", time.Since(start), listing, err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := lifecycle.List(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled list: %v", err)
		}
	})
}

type stalledStatus struct {
	backend.Backend
	calls           int
	cancelOnTimeout bool
}

func (b *stalledStatus) Status(ctx context.Context, id backend.ID) (backend.Status, error) {
	b.calls++
	<-ctx.Done()
	if b.cancelOnTimeout {
		return backend.Status{}, context.Canceled
	}
	return backend.Status{}, ctx.Err()
}

func TestStatusErrorReportsTheElapsedLimit(t *testing.T) {
	b := fake.New("podman")
	l := sandbox.Lifecycle{Dir: filepath.Join(t.TempDir(), "state"), Adapters: testAdapters(b)}
	record, err := l.Create(t.Context(), "demo", "podman")
	if err != nil {
		t.Fatal(err)
	}
	for _, cancelled := range []bool{false, true} {
		l.Adapters = testAdapters(&stalledStatus{Backend: b, cancelOnTimeout: cancelled})
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			_, err := l.Start(t.Context(), record.Name)
			elapsed := time.Since(start)
			if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), fmt.Sprintf("%d-second status check limit", elapsed/time.Second)) ||
				!strings.Contains(err.Error(), "timed out") || errors.Is(err, context.Canceled) != cancelled {
				t.Errorf("wrong status limit or lost adapter cause after %v (cancelOnTimeout=%t): %v", elapsed, cancelled, err)
			}
		})
	}
}

func TestListBoundsTotalStatusTimeAndKeepsEveryRecord(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		body := `{"schema_version":1,"id":"` + name + `","name":"` + name + `","backend":"podman"}`
		if err := os.WriteFile(filepath.Join(dir, "sandbox-"+name+".json"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, cancelled := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancelOnTimeout=%t", cancelled), func(t *testing.T) {
			b := &stalledStatus{Backend: fake.New("podman"), cancelOnTimeout: cancelled}
			lifecycle := sandbox.Lifecycle{Dir: dir, Adapters: testAdapters(b)}
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				listing, err := lifecycle.List(t.Context())
				if err != nil || time.Since(start) != 15*time.Second || b.calls != 3 || len(listing.Sandboxes) != 5 {
					t.Fatalf("list after %v and %d status calls: %+v, %v", time.Since(start), b.calls, listing, err)
				}
				for i, row := range listing.Sandboxes {
					wantDetail := "check_timeout"
					if i >= 3 {
						wantDetail = "check_skipped"
					}
					if row.StatusReason != sandbox.ReasonStatusUnverified || row.StatusDetail != wantDetail || (i >= 3 && !strings.Contains(row.StatusMessage, "15-second limit")) {
						t.Errorf("row %d: %+v", i, row)
					}
				}
			})
		})
	}
}

type stalledStart struct{ backend.Backend }

func (b stalledStart) Start(ctx context.Context, id backend.ID, expected backend.SandboxName) error {
	if err := b.Backend.Start(ctx, id, expected); err != nil {
		return err
	}
	<-ctx.Done()
	return ctx.Err()
}

func TestTimedOutStartCleansUpAndReleasesTheName(t *testing.T) {
	b := fake.New("podman")
	l := sandbox.Lifecycle{Dir: filepath.Join(t.TempDir(), "state"), Adapters: testAdapters(stalledStart{b})}
	record, err := l.Create(t.Context(), "demo", "podman")
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		_, err := l.Start(t.Context(), record.Name)
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 10*time.Minute {
			t.Fatalf("start after %v: %v", time.Since(start), err)
		}
	})
	if status, err := b.Status(t.Context(), record.ID); err != nil || status.Running {
		t.Errorf("after timeout: %+v, %v", status, err)
	}
	if _, err := l.Delete(t.Context(), record, backend.DeleteOptions{RemoveVolumes: true}); err != nil {
		t.Fatalf("delete after timeout: %v", err)
	}
}

type cancelledAfterStop struct {
	backend.Backend
	cancel  context.CancelFunc
	checked bool
}

func (b *cancelledAfterStop) Stop(ctx context.Context, id backend.ID, name backend.SandboxName) error {
	if err := b.Backend.Stop(ctx, id, name); err != nil {
		return err
	}
	b.cancel()
	b.cancel = nil
	return nil
}

func (b *cancelledAfterStop) Status(ctx context.Context, id backend.ID) (backend.Status, error) {
	if b.cancel == nil {
		deadline, ok := ctx.Deadline()
		b.checked = ok && ctx.Err() == nil && time.Until(deadline) <= 5*time.Second
	}
	return b.Backend.Status(ctx, id)
}

func TestStopStillConfirmsTheOutcomeAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	b := &cancelledAfterStop{Backend: fake.New("podman"), cancel: cancel}
	l := sandbox.Lifecycle{Dir: filepath.Join(t.TempDir(), "state"), Adapters: testAdapters(b)}
	record, err := l.Create(t.Context(), "demo", "podman")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Stop(ctx, record.Name); err != nil || !b.checked {
		t.Fatalf("stop: %v, checked: %v", err, b.checked)
	}
}

type stalledCleanup struct{ stalledStart }

func (stalledCleanup) Stop(ctx context.Context, _ backend.ID, _ backend.SandboxName) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestChangeAndCleanupTimeoutMessagesIdentifyTheirLimits(t *testing.T) {
	b := stalledCleanup{stalledStart{fake.New("podman")}}
	l := sandbox.Lifecycle{Dir: filepath.Join(t.TempDir(), "state"), Adapters: testAdapters(b)}
	record, err := l.Create(t.Context(), "demo", "podman")
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		_, err := l.Start(t.Context(), record.Name)
		var recovery *sandbox.RecoveryError
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "10-minute change limit") || !strings.Contains(err.Error(), "30-second cleanup limit") || !errors.As(err, &recovery) || recovery.Next != sandbox.RetryStop {
			t.Errorf("want both limits and a recovery command: %v", err)
		}
	})
}

func TestDuplicateRegistrationCannotReplaceAnAdapter(t *testing.T) {
	l := sandbox.Lifecycle{Dir: filepath.Join(t.TempDir(), "state"), Adapters: testAdapters(fake.New("podman"))}
	other := fake.New("podman")
	l.Adapters.Register(other.Declaration(), other)
	if _, err := l.Create(t.Context(), "demo", "podman"); err == nil || !strings.Contains(err.Error(), "invalid adapter registration") {
		t.Fatalf("duplicate registration: %v", err)
	}
	if _, err := os.Stat(l.Dir); !os.IsNotExist(err) {
		t.Errorf("unexpected state directory after refused registration: %v", err)
	}
}

func TestDeleteProtectsAnExistingVolumeReferenceBeforeCallingTheBackend(t *testing.T) {
	b := fake.New("podman")
	l := sandbox.Lifecycle{Dir: filepath.Join(t.TempDir(), "state"), Adapters: testAdapters(b)}
	r, err := l.Create(t.Context(), "demo", "podman")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(l.Dir, r.VolumeReferenceFile())
	if err := os.WriteFile(path, []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Delete(t.Context(), r, backend.DeleteOptions{}); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("delete: %v", err)
	}
	if _, err := b.Status(t.Context(), r.ID); err != nil {
		t.Errorf("backend changed: %v", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "existing" {
		t.Errorf("reference changed: %q, %v", data, err)
	}
	if _, err := l.Delete(t.Context(), r, backend.DeleteOptions{RemoveVolumes: true}); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "existing" {
		t.Errorf("unrelated reference changed: %q, %v", data, err)
	}
}

type cancelListing struct {
	backend.Backend
	cancel context.CancelFunc
}

func (b cancelListing) Status(ctx context.Context, id backend.ID) (backend.Status, error) {
	b.cancel()
	return backend.Status{}, context.Canceled
}

func TestCancelledListPreservesAdapterDiagnosticsForUncheckedRecords(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	l := sandbox.Lifecycle{Dir: filepath.Join(t.TempDir(), "state"), Adapters: testAdapters(cancelListing{fake.New("podman"), cancel})}
	if err := os.Mkdir(l.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, backendName := range map[string]string{"first": "podman", "later": "unknown"} {
		body := `{"schema_version":1,"id":"` + name + `","name":"` + name + `","backend":"` + backendName + `"}`
		if err := os.WriteFile(filepath.Join(l.Dir, "sandbox-"+name+".json"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	listing, err := l.List(ctx)
	if !errors.Is(err, context.Canceled) || len(listing.Sandboxes) != 2 {
		t.Fatalf("cancelled list: %+v, %v", listing, err)
	}
	if interrupted := listing.Sandboxes[0]; interrupted.StatusDetail != sandbox.DetailCheckSkipped {
		t.Errorf("interrupted check: %+v", interrupted)
	}
	row := listing.Sandboxes[1]
	if row.AdapterProblem != sandbox.UnrecognizedBackend || !strings.Contains(row.AdapterMessage, "trusted backup") ||
		strings.Contains(row.AdapterMessage, "prompt-jail ") || row.StatusDetail != sandbox.DetailCheckSkipped || !strings.Contains(row.StatusMessage, "cancelled") {
		t.Errorf("unchecked record lost a diagnostic: %+v", row)
	}
}

func TestPreviewCreateReportsUnrecognizedBackend(t *testing.T) {
	l := sandbox.Lifecycle{Dir: filepath.Join(t.TempDir(), "empty")}
	err := l.PreviewCreate("demo", "unknown")
	codes, problem := sandbox.PreviewBlockers(err)
	if len(codes) != 1 || codes[0] != "adapter_unavailable" || problem != "unrecognized_backend" {
		t.Errorf("preview for unrecognized backend: codes=%v, problem=%q, err=%v", codes, problem, err)
	}
}

type cancelAfterStatus struct {
	backend.Backend
	cancel context.CancelFunc
}

func (b cancelAfterStatus) Status(ctx context.Context, id backend.ID) (backend.Status, error) {
	status, err := b.Backend.Status(ctx, id)
	b.cancel()
	return status, err
}

func TestCancelledListKeepsCompletedStatus(t *testing.T) {
	b := fake.New("podman")
	l := sandbox.Lifecycle{Dir: filepath.Join(t.TempDir(), "state"), Adapters: testAdapters(b)}
	for _, name := range []backend.SandboxName{"first", "later"} {
		if _, err := l.Create(t.Context(), name, "podman"); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	l.Adapters = testAdapters(cancelAfterStatus{b, cancel})
	listing, err := l.List(ctx)
	if !errors.Is(err, context.Canceled) || len(listing.Sandboxes) != 2 {
		t.Fatalf("cancelled list: %+v, %v", listing, err)
	}
	first, later := listing.Sandboxes[0], listing.Sandboxes[1]
	if first.Status != sandbox.StatusStopped || first.StatusDetail != "" || later.StatusDetail != sandbox.DetailCheckSkipped {
		t.Errorf("want the completed result and the skipped check, got %+v", listing.Sandboxes)
	}
}

func TestAdapterCancellationIsNotAListingCancellation(t *testing.T) {
	b := fake.New("podman")
	l := sandbox.Lifecycle{Dir: filepath.Join(t.TempDir(), "state"), Adapters: testAdapters(b)}
	if _, err := l.Create(t.Context(), "demo", "podman"); err != nil {
		t.Fatal(err)
	}
	l.Adapters = testAdapters(cancelListing{b, func() {}})
	listing, err := l.List(t.Context())
	if err != nil || len(listing.Sandboxes) != 1 {
		t.Fatalf("list: %+v, %v", listing, err)
	}
	row := listing.Sandboxes[0]
	if row.StatusDetail != sandbox.DetailBackendError || row.StatusMessage != "The backend cancelled its status check." {
		t.Errorf("want a backend cancellation, got %+v", row)
	}
}

type rejectedCreate struct {
	backend.Backend
	cause error
}

func (b rejectedCreate) Create(context.Context, backend.SandboxRequest) error {
	return b.cause
}

func TestCreateReportsCompletedRollbackAfterBackendFailure(t *testing.T) {
	for _, cause := range []error{backend.ErrExists, errors.New("backend create failed")} {
		b := rejectedCreate{fake.New("podman"), cause}
		l := sandbox.Lifecycle{Dir: filepath.Join(t.TempDir(), "state"), Adapters: testAdapters(b)}
		_, err := l.Create(t.Context(), "demo", "podman")
		recovery, ok := errors.AsType[*sandbox.RecoveryError](err)
		if sandbox.CreationBlocker(err) != nil || !errors.Is(err, cause) || !ok || recovery.Rollback != sandbox.RecordRemoved || recovery.Next != sandbox.RetryCreate {
			t.Fatalf("create = %v, want completed rollback and retry after %v", err, cause)
		}
		listing, err := l.List(t.Context())
		if err != nil || len(listing.Sandboxes) != 0 || len(listing.RecordErrors) != 0 {
			t.Errorf("list after rollback = %+v, %v", listing, err)
		}
	}
}

func TestInvalidNameBlocksCreationBeforeOpeningTheStore(t *testing.T) {
	l := sandbox.Lifecycle{Dir: filepath.Join(t.TempDir(), "state")}
	_, err := l.Create(t.Context(), "Invalid", "podman")
	if cause := sandbox.CreationBlocker(err); cause == nil || !strings.Contains(cause.Error(), "invalid sandbox name") {
		t.Errorf("missing name validation failure before publication: %v", err)
	}
	if _, err := os.Stat(l.Dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("state directory after invalid name: %v", err)
	}
}
