package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
	"github.com/grauzone-labs/prompt-jail/internal/backend/fake"
)

func TestASecondProcessCannotChangeTheSameNameWhileLocked(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip("lifecycle changes are supported on Linux and Windows")
	}
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	startChild := func(wantLock bool) error {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStateStoreLockInChildProcess$")
		cmd.Env = append(os.Environ(), "PROMPT_JAIL_TEST_LOCK_DIR="+dir, fmt.Sprintf("PROMPT_JAIL_TEST_WANT_LOCK=%t", wantLock))
		output, err := cmd.CombinedOutput()
		if err != nil || !bytes.Contains(output, []byte("checked the lock")) {
			return fmt.Errorf("lock check in second process: %v\n%s", err, output)
		}
		return nil
	}

	if err := withLock(t.Context(), dir, "demo", func(_ *os.Root) error {
		// Closing another handle to the same file must not release demo's lock.
		if err := withLock(t.Context(), dir, "other", func(_ *os.Root) error { return nil }); err != nil {
			return err
		}
		return startChild(false)
	}); err != nil {
		t.Fatal(err)
	}
	if err := startChild(true); err != nil {
		t.Fatal(err)
	}
}

func TestStateStoreLockInChildProcess(t *testing.T) {
	dir := os.Getenv("PROMPT_JAIL_TEST_LOCK_DIR")
	if dir == "" {
		return
	}
	root, err := openStateRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	wantLock := os.Getenv("PROMPT_JAIL_TEST_WANT_LOCK") == "true"
	if err := checkIdle(root, "demo"); (wantLock && err != nil) || (!wantLock && !errors.Is(err, ErrBusy)) {
		t.Fatalf("checkIdle while parent holds lock = %t: %v", !wantLock, err)
	}
	if err := checkIdle(root, "other"); err != nil {
		t.Fatalf("unrelated name: %v", err)
	}
	// The parent keeps the lock until this process exits in the first run.
	ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancel()
	err = withLock(ctx, dir, "demo", func(root *os.Root) error {
		return root.WriteFile("second-process", nil, 0600)
	})
	if wantLock {
		if err != nil {
			t.Fatal(err)
		}
	} else if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "before changing a sandbox or its record") {
		t.Fatalf("acquire held lock: %v, want deadline exceeded before any sandbox changes", err)
	}
	fmt.Println("checked the lock")
}

func TestCreateLockTimeoutLeavesTheNameFree(t *testing.T) {
	if checkChangeSupport() != nil {
		t.Skip("lifecycle changes require Linux or Windows")
	}
	l := Lifecycle{Dir: filepath.Join(t.TempDir(), "state")}
	if err := os.Mkdir(l.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	b := fake.New("podman")
	l.Adapters.Register(b.Declaration(), b)
	synctest.Test(t, func(t *testing.T) {
		err := withLock(t.Context(), l.Dir, "demo", func(root *os.Root) error {
			start := time.Now()
			record, err := l.Create(t.Context(), "demo", "podman")
			if time.Since(start) != LockTimeout || !errors.Is(CreationBlocker(err), ErrBusy) || !strings.Contains(err.Error(), "No new record") {
				t.Errorf("expected a refusal before publication after the lock timeout, got %v", err)
			}
			if _, err := b.Status(t.Context(), record.ID); !errors.Is(err, backend.ErrNotFound) {
				t.Errorf("backend after timeout: %v", err)
			}
			return checkNameFree(root, "demo")
		})
		if err != nil {
			t.Fatal(err)
		}
	})
	if _, err := l.Create(t.Context(), "demo", "podman"); err != nil {
		t.Fatalf("retry after unlocking: %v", err)
	}
}

func TestStartAndStopWaitForTheLockBeforeChangingTheSandbox(t *testing.T) {
	if checkChangeSupport() != nil {
		t.Skip("lifecycle changes are supported on Linux and Windows")
	}
	for _, action := range []string{"start", "stop"} {
		t.Run(action, func(t *testing.T) {
			l := Lifecycle{Dir: filepath.Join(t.TempDir(), "state")}
			b := fake.New("podman")
			l.Adapters.Register(b.Declaration(), b)
			record, err := l.Create(t.Context(), "demo", "podman")
			if err != nil {
				t.Fatal(err)
			}
			change := l.Start
			running := action == "stop"
			if running {
				if _, err := l.Start(t.Context(), record.Name); err != nil {
					t.Fatal(err)
				}
				change = l.Stop
			}
			synctest.Test(t, func(t *testing.T) {
				err := withLock(t.Context(), l.Dir, record.Name, func(_ *os.Root) error {
					start := time.Now()
					_, err := change(t.Context(), record.Name)
					if elapsed := time.Since(start); elapsed != 10*time.Second {
						t.Errorf("waited %v for the lock, want 10s", elapsed)
					}
					return err
				})
				if !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "is busy") ||
					!strings.Contains(err.Error(), "10-second lock limit") || !strings.Contains(err.Error(), "Retry") {
					t.Fatalf("held lock: %v, want a busy message with the limit and retry advice", err)
				}
			})
			status, err := b.Status(t.Context(), record.ID)
			if err != nil || status.Running != running {
				t.Fatalf("after timeout: status = %+v, error = %v, want running = %t", status, err, running)
			}
			if _, err := change(t.Context(), record.Name); err != nil {
				t.Fatalf("retry after unlocking: %v", err)
			}
			status, err = b.Status(t.Context(), record.ID)
			if err != nil || status.Running == running {
				t.Fatalf("after retry: status = %+v, error = %v, want running = %t", status, err, !running)
			}
		})
	}
}

func TestNamesShareOneLockFileButCanChangeIndependently(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip("lifecycle changes require Linux or Windows")
	}
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	err := withLock(t.Context(), dir, "first", func(_ *os.Root) error {
		l := Lifecycle{Dir: dir}
		if err := l.PreviewCreate("first", "podman"); !errors.Is(err, ErrBusy) {
			t.Errorf("preview missed the held lock before publication: %v", err)
		}
		return withLock(t.Context(), dir, "second", func(_ *os.Root) error { return nil })
	})
	if err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 || files[0].Name() != ".lock" {
		t.Fatalf("expected one shared lock file: %v, %v", files, err)
	}
}

func TestListRefreshesAReusedNameOnlyAfterTheWriterUnlocks(t *testing.T) {
	if checkChangeSupport() != nil {
		t.Skip("lifecycle changes require Linux or Windows")
	}
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := openStateRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	probe := lockProbe{root: root}
	defer probe.close()

	// The initial scan saw the old sandbox. Another command has since
	// deleted it and is creating its replacement under the same name.
	scanned := Record{Name: "demo", ID: "original", Backend: "podman"}
	replacement := scanned
	replacement.ID = "replacement"
	err = withLock(t.Context(), dir, scanned.Name, func(writer *os.Root) error {
		if _, err := writeRecord(writer, replacement); err != nil {
			return err
		}
		got, problem, err := probe.refreshRecord(scanned)
		if got != scanned || problem != nil || !errors.Is(err, ErrBusy) {
			t.Errorf("while locked: got %+v, %v, %v, want the initial row marked busy", got, problem, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got, problem, err := probe.refreshRecord(scanned)
	if got != replacement || problem != nil || err != nil {
		t.Errorf("after unlock: got %+v, %v, %v, want the replacement", got, problem, err)
	}
}

func TestLockProbeDoesNotWriteOrTrustAnUnsafeLock(t *testing.T) {
	if checkChangeSupport() != nil {
		t.Skip("no lifecycle changes on this OS")
	}
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := openStateRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	record := Record{Name: "demo", ID: "demo-id", Backend: "podman"}
	if _, err := writeRecord(root, record); err != nil {
		t.Fatal(err)
	}
	l := Lifecycle{Dir: dir}
	if _, err := l.List(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := previewName(dir, "other"); err != nil {
		t.Fatalf("preview without a lock file: %v", err)
	}
	if _, err := root.Lstat(".lock"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("probe created a lock: %v", err)
	}
	if err := root.Mkdir(".lock", 0700); err != nil {
		t.Fatal(err)
	}
	listing, err := l.List(t.Context())
	if err != nil || len(listing.Sandboxes) != 1 || listing.Sandboxes[0].StatusDetail != "lock_error" {
		t.Errorf("unsafe lock: %+v, %v", listing, err)
	} else if !strings.Contains(listing.Sandboxes[0].StatusMessage, ".lock") || strings.Contains(listing.Sandboxes[0].StatusMessage, "prompt-jail ") {
		t.Errorf("lock diagnostic should identify the lock without a CLI command: %+v", listing)
	}
	if _, err := l.Target("demo"); err == nil || !strings.Contains(err.Error(), ".lock") {
		t.Errorf("target with unsafe lock: %v", err)
	}
}

// Simulate another writer publishing the destination after the preflight
// check. Neither the active record nor a saved reference may be replaced.
func TestPublicationNeverReplacesALateDestination(t *testing.T) {
	if checkChangeSupport() != nil {
		t.Skip("no lifecycle changes on this OS")
	}
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := openStateRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	record := Record{Name: "demo", ID: "original", Backend: "podman"}
	if err := checkNameFree(root, record.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := writeRecord(root, record); err != nil {
		t.Fatal(err)
	}
	other := record
	other.ID = "replacement"
	published, err := writeRecord(root, other)
	if published {
		t.Error("late conflict reported a successful publication")
	}
	var recovery *RecoveryError
	if !errors.Is(err, os.ErrExist) || !errors.As(err, &recovery) || recovery.Next != CheckStatus {
		t.Errorf("a late name conflict must suggest checking the existing record: %v", err)
	}
	if _, err := root.Lstat(".pending-demo"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("failed publication left a temporary record: %v", err)
	}
	if err := checkVolumeReferenceFree(root, record); err != nil {
		t.Fatal(err)
	}
	ref := record.VolumeReferenceFile()
	if err := root.WriteFile(ref, []byte("existing reference"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, _ := PreviewBlockers(checkVolumeReferenceFree(root, record)); len(got) != 1 || got[0] != "volume_reference_conflict" {
		t.Errorf("existing reference classified as %v", got)
	}
	if removed, err := finishDelete(root, record, true); removed != RecordNotRemoved || !errors.Is(err, os.ErrExist) || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("publishing over a reference: removed=%v err=%v", removed, err)
	}
	if got, problem := readRecord(root, record.Name); problem != nil || got != record {
		t.Errorf("active record changed: %+v, %v", got, problem)
	}
	if data, err := root.ReadFile(ref); err != nil || string(data) != "existing reference" {
		t.Errorf("saved reference changed: %q, %v", data, err)
	}
	if err := root.Remove(ref); err != nil {
		t.Fatal(err)
	}
	if removed, err := finishDelete(root, record, true); removed != RecordRemoved || err != nil {
		t.Errorf("retry after resolving conflict: removed=%v err=%v", removed, err)
	}
}

func TestRecordPublicationRequiresTwoLocalFileNames(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, name := range []string{"", ".", "..", "../record", "sub/record", "/record"} {
		if err := publishRecord(root, name, "record"); !errors.Is(err, os.ErrInvalid) {
			t.Errorf("source %q: %v", name, err)
		}
		if err := publishRecord(root, "record", name); !errors.Is(err, os.ErrInvalid) {
			t.Errorf("destination %q: %v", name, err)
		}
	}
}

func TestAdapterCheckOnlyRunsOnContentionAndCannotOverrideReleasedLock(t *testing.T) {
	if checkChangeSupport() != nil {
		t.Skip("requires lifecycle locking")
	}
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := openStateRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	held, err := openLock(root, true)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if ok, err := tryLock(held, lockOffset("demo"), true); err != nil || !ok {
		t.Fatalf("acquire test lock: %v %v", ok, err)
	}
	for _, name := range []backend.SandboxName{"other", "demo"} {
		checked, acted := false, false
		err := withLockCheck(t.Context(), dir, name, func(*os.Root) error {
			checked = true
			if err := held.Close(); err != nil {
				t.Fatal(err)
			}
			return errors.New("stale adapter diagnosis")
		}, func(*os.Root) error {
			acted = true
			return nil
		})
		if err != nil || !acted || checked != (name == "demo") {
			t.Fatalf("name=%q, checked=%t, acted=%t, err=%v", name, checked, acted, err)
		}
	}
}

func TestReferenceLookupFailureKeepsCausePrivate(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	record := Record{Name: "demo", Backend: "podman", ID: "example"}
	err = checkVolumeReferenceFree(root, record)
	if !errors.Is(err, os.ErrClosed) {
		t.Fatalf("want preserved cause, got %v", err)
	}
	if strings.Contains(err.Error(), "statat") || strings.Contains(err.Error(), root.Name()) || strings.Contains(err.Error(), record.VolumeReferenceFile()) ||
		!strings.Contains(err.Error(), "check the volume reference") {
		t.Errorf("unexpected lookup diagnostic: %v", err)
	}
	if got, _ := PreviewBlockers(err); len(got) != 1 || got[0] != "store_unreadable" {
		t.Errorf("%v classified as %v", err, got)
	}
}

func TestUnrelatedErrorsDoNotImplyAStoreFailure(t *testing.T) {
	l := Lifecycle{Dir: filepath.Join(t.TempDir(), "empty")}
	for _, err := range []error{
		&os.PathError{Op: "open", Path: "unrelated", Err: os.ErrExist},
		l.PreviewCreate("Invalid", "podman"),
		l.PreviewCreate("demo", "Invalid"),
	} {
		if got, _ := PreviewBlockers(err); len(got) != 0 {
			t.Errorf("%v classified as %v", err, got)
		}
	}
}

func TestLockDiagnosticUsesCompleteSentences(t *testing.T) {
	for message, want := range map[string]string{
		"":                   "Could not check the state store lock.",
		"échec":              "Échec.",
		"permission denied.": "Permission denied.",
	} {
		if got := lockDiagnostic(errors.New(message)); got != want {
			t.Errorf("lockDiagnostic(%q) = %q, want %q", message, got, want)
		}
	}
}

func TestNameConflictKeepsLockFailureSeparate(t *testing.T) {
	if checkChangeSupport() != nil {
		t.Skip("no lifecycle changes on this OS")
	}
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	err := withLock(t.Context(), dir, "demo", func(root *os.Root) error {
		if _, err := writeRecord(root, Record{Name: "demo", ID: "first", Backend: "podman"}); err != nil {
			return err
		}
		err := previewName(dir, "demo")
		conflict, ok := errors.AsType[*NameConflict](err)
		if !ok || !errors.Is(conflict.LockErr, ErrBusy) || errors.Is(err, ErrBusy) {
			t.Errorf("a reserved name must remain a conflict even while the lock is busy: %v", err)
		}
		codes, _ := PreviewBlockers(err)
		if len(codes) != 2 || codes[0] != BlockNameConflict || codes[1] != DetailBusy {
			t.Errorf("preview codes: %v", codes)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSkippedRecordKeepsAnIndependentReleaseFailure(t *testing.T) {
	lockErr := lockError{&os.PathError{Op: "unlock", Path: "/private/path", Err: os.ErrPermission}}
	gone := RecordError{Kind: RecordReadError, Path: "gone", cause: os.ErrNotExist}
	future := RecordError{Kind: RecordUnsupportedVersion, Path: "future", Message: "unsupported schema version 7"}
	var listing Listing
	listing.skipRecord(gone, nil)
	listing.skipRecord(gone, lockErr)
	listing.skipRecord(future, lockErr)
	if len(listing.RecordErrors) != 2 || listing.RecordErrors[0].Kind != RecordChanged || listing.RecordErrors[1].Kind != RecordUnsupportedVersion {
		t.Fatalf("want only the two failed lock releases: %+v", listing.RecordErrors)
	}
	for _, problem := range listing.RecordErrors {
		message := strings.Join(problem.ListingDetails(), " ")
		if !strings.Contains(message, "state store lock") || strings.Contains(message, "/private/path") || strings.Contains(message, "unlock") {
			t.Errorf("missing or unredacted lock diagnostic: %s", message)
		}
		if problem.Kind == RecordUnsupportedVersion {
			if problem.Message != future.Message || !strings.HasPrefix(message, future.Message+". Keep the record in place. "+VersionAdvice+" ") {
				t.Errorf("the lock diagnostic must follow the intact version advice: %s", message)
			}
		}
	}
}

func TestVersionAdviceFollowsCompleteSentences(t *testing.T) {
	problem := RecordError{Kind: RecordUnsupportedVersion, Message: "Unsupported schema version 7."}
	if got := strings.Join(problem.ListingDetails(), " "); got != problem.Message+" Keep the record in place. "+VersionAdvice {
		t.Errorf("version guidance = %q", got)
	}
}
