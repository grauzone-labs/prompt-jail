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
	if err := checkIdle(root, "demo"); (wantLock && err != nil) || (!wantLock && !errors.Is(err, errBusy)) {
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

func TestBusySandboxReportsThatTheCommandCanBeRetried(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip("lifecycle changes are supported on Linux and Windows")
	}
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		err := withLock(t.Context(), dir, "demo", func(_ *os.Root) error {
			return withLock(t.Context(), dir, "demo", func(_ *os.Root) error {
				return errors.New("second operation took the held lock")
			})
		})
		if err == nil || !strings.Contains(err.Error(), "is busy") || !strings.Contains(err.Error(), "10-second lock limit") || !strings.Contains(err.Error(), "Retry") {
			t.Fatalf("acquire held lock = %v, want a busy-store message", err)
		}
	})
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
	if err := writeRecord(root, record); err != nil {
		t.Fatal(err)
	}
	l := Lifecycle{Dir: dir}
	if _, err := l.List(t.Context()); err != nil {
		t.Fatal(err)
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
	if err := writeRecord(root, record); err != nil {
		t.Fatal(err)
	}
	other := record
	other.ID = "replacement"
	if err := writeRecord(root, other); !errors.Is(err, os.ErrExist) {
		t.Errorf("publication must fail if the name was taken: %v", err)
	}
	if err := checkVolumeReferenceFree(root, record); err != nil {
		t.Fatal(err)
	}
	ref := record.VolumeReferenceFile()
	if err := root.WriteFile(ref, []byte("existing reference"), 0600); err != nil {
		t.Fatal(err)
	}
	if removed, err := finishDelete(root, record, true); removed || !errors.Is(err, os.ErrExist) || !strings.Contains(err.Error(), "already exists") {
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
	if removed, err := finishDelete(root, record, true); !removed || err != nil {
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
