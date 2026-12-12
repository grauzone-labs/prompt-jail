package sandbox

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
	"github.com/grauzone-labs/prompt-jail/internal/backend/fake"
)

func testAdapters(b backend.Backend) Adapters {
	var adapters Adapters
	adapters.Register(b.Declaration(), b)
	return adapters
}

func TestStoreRefusesAGroupWritableStateDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0770); err != nil {
		t.Fatal(err)
	}
	err := withLock(t.Context(), dir, "demo", func(_ *os.Root) error {
		return errors.New("the write was allowed")
	})
	if err == nil || !strings.Contains(err.Error(), "remove group and other write permissions") {
		t.Fatalf("write = %v, want a state directory permission error", err)
	}
	lifecycle := Lifecycle{Dir: dir, Adapters: testAdapters(fake.New("podman"))}
	_, listErr := lifecycle.List(t.Context())
	_, targetErr := lifecycle.Target("demo")
	for _, check := range []struct {
		name string
		err  error
	}{
		{"list", listErr},
		{"target", targetErr},
		{"preview create", lifecycle.PreviewCreate("demo", "podman")},
	} {
		if check.err == nil || !strings.Contains(check.err.Error(), "remove group and other write permissions") {
			t.Errorf("%s = %v, want a state directory permission error", check.name, check.err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, ".lock")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("refused write created the lock: %v", err)
	}
}

func TestUnreadableRecordReportsItsPathAndRestoreAdvice(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires Linux to enforce file permissions for the running user")
	}
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, recordFile("demo"))
	if err := os.WriteFile(path, nil, 0); err != nil {
		t.Fatal(err)
	}
	lifecycle := Lifecycle{Dir: dir}
	listing, err := lifecycle.List(t.Context())
	if err != nil || len(listing.Sandboxes) != 0 || len(listing.RecordErrors) != 1 {
		t.Fatalf("list = %+v, %v, want one unreadable record", listing, err)
	}
	_, targetErr := lifecycle.Target("demo")
	for _, err := range []error{listing.RecordErrors[0], targetErr} {
		if !errors.Is(err, fs.ErrPermission) || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "Check that your account can read this file") {
			t.Errorf("unreadable record = %v, want the record path and restore advice", err)
		}
	}
}

func TestUnreadableStateDirectoryGivesAccessGuidance(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires Linux to enforce directory permissions for the running user")
	}
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(dir, 0700); err != nil {
			t.Error(err)
		}
	})
	lifecycle := Lifecycle{Dir: dir}
	_, listErr := lifecycle.List(t.Context())
	previewErr := lifecycle.PreviewCreate("demo", "podman")
	for _, err := range []error{listErr, previewErr} {
		if !errors.Is(err, fs.ErrPermission) || !strings.Contains(err.Error(), dir) || !strings.Contains(err.Error(), "can read and enter this directory") {
			t.Errorf("unreadable directory = %v, want the directory path and access guidance", err)
		}
	}
	if previewErr == nil || !strings.Contains(previewErr.Error(), "Another blocker: the state directory could not be opened") {
		t.Errorf("create preview = %v, want the second blocker phrased as a failure", previewErr)
	}
}

func TestNextRecordWriteReplacesAnInterruptedTemporaryFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	pending := filepath.Join(dir, ".pending-demo")
	if err := os.WriteFile(pending, []byte("{unfinished"), 0600); err != nil {
		t.Fatal(err)
	}
	before, err := (Lifecycle{Dir: dir}).List(t.Context())
	if err != nil || len(before.Sandboxes)+len(before.RecordErrors) != 0 {
		t.Fatalf("interrupted write visible in list: %+v, %v", before, err)
	}
	if err := previewName(dir, "demo"); err != nil {
		t.Fatalf("interrupted write reserved the name: %v", err)
	}
	if data, err := os.ReadFile(pending); err != nil || string(data) != "{unfinished" {
		t.Fatalf("read-only checks changed the pending file: %q, %v", data, err)
	}
	want := Record{Name: "demo", ID: "new-id", Backend: "podman"}
	if err := withLock(t.Context(), dir, "demo", func(root *os.Root) error {
		_, err := writeRecord(root, want)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(pending); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("temporary record remains after publish: %v", err)
	}
	listing, err := (Lifecycle{Dir: dir}).List(t.Context())
	if err != nil || len(listing.RecordErrors) != 0 || len(listing.Sandboxes) != 1 || listing.Sandboxes[0].Record != want {
		t.Fatalf("list records = %v, %v, want %v", listing, err, want)
	}
}

func TestRecordRemovalDistinguishesAFailedDirectorySync(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires Linux to enforce directory read permissions for the running user")
	}
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(dir, 0700); err != nil {
			t.Error(err)
		}
	})
	const name = backend.SandboxName("demo")
	err := withLock(t.Context(), dir, "demo", func(root *os.Root) error {
		if _, err := writeRecord(root, Record{Name: name, ID: "demo-id", Backend: "podman"}); err != nil {
			return err
		}
		// Write and search access allow unlinking the file, but the sync
		// path cannot open the directory for reading afterwards.
		if err := os.Chmod(dir, 0300); err != nil {
			return err
		}
		removal, err := removeRecord(root, name)
		if removal != RecordRemovalUnsynced {
			t.Error("the state store did not report the completed removal")
		}
		return err
	})
	if !errors.Is(err, fs.ErrPermission) || !strings.Contains(err.Error(), `removed the record of sandbox "demo"`) {
		t.Fatalf("removeRecord = %v, want the completed removal and sync error", err)
	}
	if _, err := os.Stat(filepath.Join(dir, recordFile(name))); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("record after removal = %v, want ErrNotExist", err)
	}
}

func TestDeleteCanRetryWhenUnlinkingTheRecordFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires Linux to enforce directory write permissions for the running user")
	}
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	lifecycle := Lifecycle{
		Dir:      dir,
		Adapters: testAdapters(changePermissionsAfterDelete{adapter, dir, 0500}),
	}
	record, err := lifecycle.Create(t.Context(), "demo", "podman")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(dir, 0700); err != nil {
			t.Error(err)
		}
	})
	options := backend.DeleteOptions{RemoveVolumes: true}
	result, err := lifecycle.Delete(t.Context(), record, options)
	if !result.SandboxDeleted || result.RecordRemoval != RecordNotRemoved {
		t.Errorf("backend deleted the sandbox but unlink failed: %+v", result)
	}
	var recovery *RecoveryError
	if !errors.Is(err, fs.ErrPermission) || !errors.As(err, &recovery) || recovery.Next != RetryDelete {
		t.Fatalf("delete = %v, want the record-removal error and retry command", err)
	}
	if strings.Contains(err.Error(), recordFile(record.Name)) || strings.Contains(err.Error(), dir) {
		t.Errorf("record removal exposed a filesystem path: %v", err)
	}
	if _, err := adapter.Status(t.Context(), record.ID); !errors.Is(err, backend.ErrNotFound) {
		t.Fatalf("backend status = %v, want already deleted", err)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	lifecycle.Adapters = testAdapters(adapter)
	result, err = lifecycle.Delete(t.Context(), record, options)
	if err != nil || result.SandboxDeleted || result.RecordRemoval != RecordRemoved {
		t.Fatalf("delete retry = %+v, %v, want only the local record removed", result, err)
	}
	if _, err := os.Stat(filepath.Join(dir, recordFile(record.Name))); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("record after retry = %v, want ErrNotExist", err)
	}
}

func TestDeleteReportsWhatTheBackendDidWhenDirectorySyncFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires Linux to enforce directory read permissions for the running user")
	}
	for _, tc := range []struct {
		removeVolumes bool
		outcome       string
	}{
		{false, "The sandbox is absent from the backend. Any volumes it had remain there"},
		{true, "The sandbox and its volumes are absent from the backend"},
	} {
		t.Run(tc.outcome, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "state")
			adapter := fake.New("podman")
			lifecycle := Lifecycle{
				Dir:      dir,
				Adapters: testAdapters(changePermissionsAfterDelete{adapter, dir, 0300}),
			}
			record, err := lifecycle.Create(t.Context(), "demo", "podman")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.Chmod(dir, 0700); err != nil {
					t.Error(err)
				}
			})
			result, err := lifecycle.Delete(t.Context(), record, backend.DeleteOptions{RemoveVolumes: tc.removeVolumes})
			wantReference := ""
			if !tc.removeVolumes {
				wantReference = filepath.Join(dir, record.VolumeReferenceFile())
			}
			if recovery, ok := errors.AsType[*RecoveryError](err); !ok || recovery.Next != CheckBeforeNameReuse {
				t.Errorf("missing name reuse warning after delete: %v", err)
			}
			if !result.SandboxDeleted || result.RecordRemoval != RecordRemovalUnsynced || result.VolumeReference != wantReference {
				t.Errorf("delete with failed directory sync = %+v, want reference %q", result, wantReference)
			}
			if !errors.Is(err, fs.ErrPermission) || !strings.Contains(err.Error(), tc.outcome) || !strings.Contains(err.Error(), "syncing the state directory failed") || !strings.Contains(err.Error(), "may not survive a crash") {
				t.Fatalf("delete = %v, want backend outcome %q and sync error", err, tc.outcome)
			}
			if strings.Contains(err.Error(), "openat ") || strings.Contains(err.Error(), "open .") || strings.Contains(err.Error(), dir) {
				t.Errorf("directory sync exposed a filesystem operation: %v", err)
			}
			if _, present := adapter.VolumeName(record.ID); present == tc.removeVolumes {
				t.Errorf("volume present = %t after delete with RemoveVolumes = %t", present, tc.removeVolumes)
			}
		})
	}
}

type changePermissionsAfterDelete struct {
	backend.Backend
	dir  string
	mode fs.FileMode
}

func (b changePermissionsAfterDelete) Delete(ctx context.Context, id backend.ID, expected backend.SandboxName, options backend.DeleteOptions) error {
	if err := b.Backend.Delete(ctx, id, expected, options); err != nil {
		return err
	}
	return os.Chmod(b.dir, b.mode)
}

func TestWriteRecordRejectsInvalidFieldsBeforePublishing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, record := range []Record{
		{Name: "demo", ID: "Demo", Backend: "podman"},
		{Name: "demo", ID: "demo-id", Backend: "Podman"},
	} {
		if err := withLock(t.Context(), dir, "demo", func(root *os.Root) error {
			_, err := writeRecord(root, record)
			return err
		}); err == nil {
			t.Errorf("writeRecord accepted %+v", record)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != ".lock" {
		t.Errorf("state directory after refused writes = %v, %v, want only the lock file", entries, err)
	}
}

func TestWritableDirectoryAdviceQuotesThePathForTheShell(t *testing.T) {
	for _, name := range []string{"ordinary", "user's $state", "with\nnewline"} {
		dir := filepath.Join(t.TempDir(), name)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0770); err != nil {
			t.Fatal(err)
		}
		_, err := (Lifecycle{Dir: dir}).List(t.Context())
		if err == nil {
			t.Fatal("list accepted a group-writable directory")
		}
		if strings.Contains(name, "\n") {
			if strings.Contains(err.Error(), "chmod go-w --") {
				t.Errorf("unexpected shell command for a path with a newline: %q", err)
			}
			continue
		}
		want := "chmod go-w -- '" + strings.ReplaceAll(dir, "'", `'\''`) + "'"
		if !strings.Contains(err.Error(), want) || (name == "ordinary" && strings.Count(err.Error(), dir) != 1) {
			t.Errorf("error = %q, want command %q", err, want)
		}
	}
}

func TestListSkipsPipesAndSymlinksAlongsideARegularRecord(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	lifecycle := Lifecycle{Dir: dir, Adapters: testAdapters(fake.New("podman"))}
	record, err := lifecycle.Create(t.Context(), "demo", "podman")
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, recordFile("pipe")), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(recordFile("demo"), filepath.Join(dir, recordFile("link"))); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, recordFile("directory")), 0700); err != nil {
		t.Fatal(err)
	}
	listing, err := lifecycle.List(t.Context())
	if err != nil || len(listing.Sandboxes) != 1 || listing.Sandboxes[0].Record != record || len(listing.RecordErrors) != 3 {
		t.Fatalf("list = %+v, %v, want only demo and three skipped records", listing, err)
	}
	for _, problem := range listing.RecordErrors {
		link := problem.Path == filepath.Join(dir, recordFile("link"))
		if strings.Contains(problem.Message, "symbolic link") != link || !strings.Contains(problem.Message, "local system administrator") {
			t.Errorf("advice does not match the file type: %v", problem)
		}
		if problem.Kind != RecordUnsafe || len(problem.RepairSteps()) != 0 || !strings.Contains(problem.Error(), "must be a regular file") {
			t.Errorf("unexpected record error: %v", problem)
		}
	}
}

func TestRecordReplacementBetweenInspectionAndOpen(t *testing.T) {
	for _, replacement := range []string{"regular file", "pipe"} {
		t.Run(replacement, func(t *testing.T) {
			dir := t.TempDir()
			name := recordFile("demo")
			path := filepath.Join(dir, name)
			if err := os.WriteFile(path, []byte("first"), 0600); err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			before, err := root.Lstat(name)
			if err != nil {
				t.Fatal(err)
			}
			// Keep the first inode alive so the replacement cannot reuse it.
			if err := os.Rename(path, path+".old"); err != nil {
				t.Fatal(err)
			}
			if replacement == "pipe" {
				if err := syscall.Mkfifo(path, 0600); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(path, []byte("second"), 0600); err != nil {
				t.Fatal(err)
			}
			data, err := readInspectedRecord(root, name, before)
			if !errors.Is(err, errRecordChanged) || data != nil {
				t.Fatalf("read replacement = %q, %v, want no bytes and errRecordChanged", data, err)
			}
		})
	}
}

func TestSharedStateParentCannotRedirectTheStore(t *testing.T) {
	// Model an exposed chain inside the test's private scratch directory.
	outer := t.TempDir()
	shared := filepath.Join(outer, "shared")
	if err := os.Mkdir(shared, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(outer, os.ModeSticky|0777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0770); err != nil {
		t.Fatal(err)
	}
	parents := []string{shared, outer}
	if err := checkParentChain(parents); err == nil || !strings.Contains(err.Error(), shared) {
		t.Fatalf("shared state parent = %v, want refusal naming %q", err, shared)
	}
	if err := os.Chmod(outer, 0700); err != nil {
		t.Fatal(err)
	}
	if err := checkParentChain(parents); err != nil {
		t.Fatalf("shared child inside a private directory: %v", err)
	}
}

func TestStateParentOwnership(t *testing.T) {
	other := uint32(os.Getuid()) + 1
	for _, mode := range []os.FileMode{0755, os.ModeSticky | 0777} {
		if trustedParentOwner("/tmp/other", mode, other) {
			t.Errorf("accepted directory owned by another user, mode %v", mode)
		}
		for _, owner := range []uint32{0, uint32(os.Getuid())} {
			if !trustedParentOwner("/tmp/owned", mode, owner) {
				t.Errorf("rejected trusted owner %d, mode %v", owner, mode)
			}
		}
	}
}

func TestStickySystemTempOwnerInUserNamespace(t *testing.T) {
	// Model an unmapped system owner even on hosts without user namespaces.
	const unmapped = 65534
	const sticky = os.ModeDir | os.ModeSticky | 0777
	for _, tc := range []struct {
		path  string
		mode  os.FileMode
		owner uint32
		want  bool
	}{
		{"/tmp", sticky, unmapped, true},
		{"/tmp/other", sticky, unmapped, false},
		{"/tmp", os.ModeDir | 0777, unmapped, false},
		{"/tmp", os.ModeSticky | 0777, unmapped, false},
		{"/tmp", sticky, 4321, false},
	} {
		if got := systemTempOwner(tc.path, tc.mode, tc.owner, unmapped); got != tc.want {
			t.Errorf("systemTempOwner(%q, %v, %d, %d) = %t", tc.path, tc.mode, tc.owner, unmapped, got)
		}
	}
}

func TestIndependentNamesCanChangeWhileAnotherBackendCallIsPending(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	other := Lifecycle{Dir: dir, Adapters: testAdapters(fake.New("podman"))}
	first := Lifecycle{Dir: dir, Adapters: testAdapters(createAnother{fake.New("podman"), other})}
	if _, err := first.Create(t.Context(), "alpha", "podman"); err != nil {
		t.Fatalf("create beta while alpha is pending: %v", err)
	}
	if listing, err := first.List(t.Context()); err != nil || len(listing.Sandboxes) != 2 {
		t.Fatalf("after both changes: %+v, %v", listing, err)
	}
}

type createAnother struct {
	backend.Backend
	other Lifecycle
}

func (b createAnother) Create(ctx context.Context, req backend.SandboxRequest) error {
	wait, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if _, err := b.other.Create(wait, "beta", "podman"); err != nil {
		return err
	}
	return b.Backend.Create(ctx, req)
}

func TestOpenStoreRejectsAReplacedStateDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := os.Rename(dir, dir+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := verifyStateDirectory(root); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("replaced directory accepted: %v", err)
	}
}

func TestSystemTempParentThroughOpenDirectory(t *testing.T) {
	info, err := os.Stat("/tmp")
	if err != nil {
		t.Fatal(err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSticky == 0 {
		t.Skip("no sticky system temporary directory")
	}
	if err := checkParents("/tmp"); err != nil {
		t.Fatalf("verify system temporary directory: %v", err)
	}
}

func TestStoreUnderAnOwnedSymlink(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(link, "state")
	if err := verifyStateParents(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := openStateRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	root.Close()
}

func TestStatePathCannotBeAPipe(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := openStateRoot(path); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("open pipe: %v", err)
	}
}

func TestStoreInsideGroupWritableChildOfPrivateParent(t *testing.T) {
	private := t.TempDir()
	if err := os.Chmod(private, 0700); err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(private, "shared")
	dir := filepath.Join(shared, "state")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0770); err != nil {
		t.Fatal(err)
	}
	root, err := openStateRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	root.Close()
	if err := os.Chmod(dir, 0770); err != nil {
		t.Fatal(err)
	}
	if root, err := openStateRoot(dir); err == nil {
		root.Close()
		t.Fatal("a private parent must never exempt the store itself")
	}
}

func TestUnsafeFilesCannotSupplyRecordsOrLocks(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	l := Lifecycle{Dir: dir, Adapters: testAdapters(fake.New("podman"))}
	r, err := l.Create(t.Context(), "demo", "podman")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, recordFile(r.Name))
	if err := os.Chmod(path, 0620); err != nil {
		t.Fatal(err)
	}
	listing, err := l.List(t.Context())
	if err != nil || len(listing.Sandboxes) != 0 || len(listing.RecordErrors) != 1 || listing.RecordErrors[0].Kind != "unsafe_file" {
		t.Errorf("list with writable record: %+v, %v", listing, err)
	}
	if _, err := l.Target(r.Name); err == nil {
		t.Error("accepted a group-writable record")
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, ".lock"), 0602); err != nil {
		t.Fatal(err)
	}
	listing, err = l.List(t.Context())
	if err != nil || len(listing.Sandboxes) != 1 {
		t.Fatalf("list with writable lock: %+v, %v", listing, err)
	}
	row := listing.Sandboxes[0]
	if row.StatusDetail != DetailLockError || strings.Contains(row.StatusMessage, dir) || !strings.Contains(row.StatusMessage, ".lock") {
		t.Errorf("expected a path-free lock diagnostic, got %+v", row)
	}
	if _, err := l.Start(t.Context(), r.Name); err == nil || !strings.Contains(err.Error(), ".lock") {
		t.Errorf("start with writable lock: %v", err)
	}
}

func TestLockRefusesSymlinkBeforeCreatingItsTarget(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("sandbox-demo.json", filepath.Join(dir, ".lock")); err != nil {
		t.Fatal(err)
	}
	if err := withLock(t.Context(), dir, "demo", func(*os.Root) error { t.Fatal("acquired a symlink lock"); return nil }); err == nil {
		t.Error("accepted a symlink lock")
	}
	if _, err := os.Lstat(filepath.Join(dir, "sandbox-demo.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("created lock symlink target: %v", err)
	}
}

func TestHardLinkedRecordAndLockAreRefused(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	l := Lifecycle{Dir: dir, Adapters: testAdapters(fake.New("podman"))}
	r, err := l.Create(t.Context(), "demo", "podman")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{recordFile(r.Name), ".lock"} {
		if err := os.Link(filepath.Join(dir, file), filepath.Join(dir, file+".alias")); err != nil {
			t.Fatal(err)
		}
	}
	listing, err := l.List(t.Context())
	if err != nil || len(listing.RecordErrors) != 1 || listing.RecordErrors[0].Kind != RecordUnsafe {
		t.Fatalf("hard-linked record: %+v, %v", listing, err)
	}
	msg := listing.RecordErrors[0].Message
	if !strings.Contains(msg, "trusted backup") || !strings.Contains(msg, "verify ownership, permissions and hard links yourself") || !strings.Contains(msg, "local system administrator") {
		t.Errorf("want verification steps with and without a backup: %s", msg)
	}
	if _, err := l.Create(t.Context(), "other", "podman"); err == nil || !strings.Contains(err.Error(), "hard link") || !strings.Contains(err.Error(), "Leave .lock in place") {
		t.Errorf("hard-linked lock: %v", err)
	}
}

func TestRenameWithoutReplacementRequiresFilesystemSupport(t *testing.T) {
	for _, cause := range []error{syscall.EINVAL, syscall.ENOSYS, syscall.EOPNOTSUPP} {
		got := renameError(cause)
		if !errors.Is(got, cause) || !strings.Contains(got.Error(), "RENAME_NOREPLACE") {
			t.Errorf("missing filesystem requirement for %v: %v", cause, got)
		}
	}
	for _, cause := range []error{nil, syscall.EEXIST, syscall.EACCES} {
		if got := renameError(cause); got != cause {
			t.Errorf("unexpected rename error for %v: %v", cause, got)
		}
	}
}

func TestUnsafeFileMessageDoesNotExposeSystemErrors(t *testing.T) {
	for _, err := range []error{
		syscall.EACCES,
		&os.PathError{Op: "inspect", Path: "/private/path", Err: syscall.EIO},
	} {
		got := unsafeStateFile{err}.Error()
		if got != "could not verify file safety. Check ownership, permissions and hard links" {
			t.Errorf("unexpected diagnostic: %q", got)
		}
	}
}

func TestFailedReferencePublicationKeepsOperationPrivate(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	record := Record{Name: "demo", Backend: "podman", ID: "demo-id"}
	removal, err := finishDelete(root, record, true)
	if removal != RecordNotRemoved || !errors.Is(err, fs.ErrClosed) || !strings.Contains(err.Error(), "could not save the volume reference") {
		t.Fatalf("want reference failure with underlying cause, got %v, %v", removal, err)
	}
	if strings.Contains(err.Error(), "openat ") || strings.Contains(err.Error(), "open .") || strings.Contains(err.Error(), root.Name()) {
		t.Errorf("reference publication exposed a filesystem operation: %v", err)
	}
}

func TestRecordCreationInReadOnlyStoreKeepsPermissionCause(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires directory permissions to be enforced")
	}
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile(".pending-stale", []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0700)
	for _, name := range []backend.SandboxName{"demo", "stale"} {
		_, err = writeRecord(root, Record{Name: name, ID: "demo-id", Backend: "podman"})
		if !errors.Is(err, fs.ErrPermission) || strings.Contains(err.Error(), ".pending-") ||
			strings.Contains(err.Error(), "openat") || strings.Contains(err.Error(), "removeat") {
			t.Errorf("%s: want permission denial without temporary path: %v", name, err)
		}
	}
}

func TestCreateAvoidsRawDirectoryOperations(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(dir, nil, 0600); err != nil {
		t.Fatal(err)
	}
	l := Lifecycle{Dir: dir, Adapters: testAdapters(fake.New("podman"))}
	_, err := l.Create(t.Context(), "demo", "podman")
	if err == nil || !strings.Contains(err.Error(), "state store") || strings.Contains(err.Error(), "mkdir ") || strings.Contains(err.Error(), dir) || strings.Contains(err.Error(), "prompt-jail ") {
		t.Errorf("want the cause without a raw mkdir operation: %v", err)
	}

	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	err = checkNameFree(root, "demo")
	if !errors.Is(err, fs.ErrClosed) || strings.Count(err.Error(), "sandbox-demo.json") != 1 || strings.Contains(err.Error(), "statat ") {
		t.Errorf("want the record location only once and no raw operation: %v", err)
	}
}

func TestRecordWriteLeavesUnexpectedTemporaryPathsAlone(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.Mkdir(".pending-folder", 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.Symlink("elsewhere", ".pending-link"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []backend.SandboxName{"folder", "link"} {
		before, err := root.Lstat(".pending-" + string(name))
		if err != nil {
			t.Fatal(err)
		}
		_, err = writeRecord(root, Record{Name: name, ID: "demo-id", Backend: "podman"})
		after, statErr := root.Lstat(".pending-" + string(name))
		if err == nil || strings.Contains(err.Error(), "prompt-jail ") || statErr != nil || !os.SameFile(before, after) {
			t.Errorf("unexpected temporary path for %s must block publication and remain intact: %v, %v", name, err, statErr)
		}
	}
}

func TestSuccessfulRollbackReportsRemovalAfterPublication(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	record := Record{Name: "demo", ID: "demo-id", Backend: "podman"}
	if _, err := writeRecord(root, record); err != nil {
		t.Fatal(err)
	}
	// The initial sync failed transiently. The rollback can sync its removal.
	cause := errors.New("initial directory sync failed")
	err = rollbackUnsyncedRecord(root, record.Name, cause)
	var recovery *RecoveryError
	if !errors.Is(err, cause) || !errors.As(err, &recovery) || recovery.Next != CheckStateDirectory {
		t.Fatalf("lost initial failure or recovery step: %v", err)
	}
	if recovery.Rollback != RecordRemoved {
		t.Errorf("rollback = %v, want completed removal", recovery.Rollback)
	}
	if !strings.Contains(err.Error(), "No backend operation was attempted") ||
		!strings.Contains(err.Error(), "The new record was removed") || strings.Contains(err.Error(), NoNewRecord) {
		t.Errorf("missing or inaccurate rollback outcome: %v", err)
	}
	if _, err := root.Lstat(recordFile(record.Name)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("record after rollback: %v", err)
	}
}

func TestRecordPublicationReportsRecoveryWhenDirectorySyncFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires directory permissions to be enforced")
	}
	for _, stage := range []string{"publication", "backend"} {
		t.Run(stage, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "state")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.Chmod(dir, 0700); err != nil {
					t.Error(err)
				}
			})
			record := Record{Name: "demo", ID: "demo-id", Backend: "podman"}
			err := withLock(t.Context(), dir, record.Name, func(root *os.Root) error {
				if stage == "backend" {
					if _, err := writeRecord(root, record); err != nil {
						return err
					}
				}
				// Removing the file succeeds, but syncing the directory fails.
				if err := os.Chmod(dir, 0300); err != nil {
					return err
				}
				if stage == "backend" {
					return recoverCreate(t.Context(), root, fake.New("podman"), record, backend.ErrExists)
				}
				published, err := writeRecord(root, record)
				if !published {
					t.Error("directory sync failed after the record was published")
				}
				return err
			})
			var recovery *RecoveryError
			if !errors.Is(err, fs.ErrPermission) || !errors.As(err, &recovery) || recovery.Next != CheckBeforeNameReuse {
				t.Fatalf("rollback = %v, want the sync error and name reuse warning", err)
			}
			if recovery.Rollback != RecordRemovalUnsynced {
				t.Errorf("rollback = %v, want removal with failed directory sync", recovery.Rollback)
			}
			if stage == "backend" && !errors.Is(err, backend.ErrExists) {
				t.Errorf("lost backend error: %v", err)
			}
			if !strings.Contains(err.Error(), "Rollback: removed the record") || !strings.Contains(err.Error(), "but syncing the state directory failed") || !strings.Contains(err.Error(), "removal may not survive a crash") {
				t.Errorf("successful removal with uncertain durability: %v", err)
			}
			if _, err := os.Stat(filepath.Join(dir, recordFile(record.Name))); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("record after rollback = %v, want ErrNotExist", err)
			}
		})
	}
}
