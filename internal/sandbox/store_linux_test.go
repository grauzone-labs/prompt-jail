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
	want := Record{Name: "demo", ID: "new-id", Backend: "podman"}
	if err := withLock(t.Context(), dir, "demo", func(root *os.Root) error { return writeRecord(root, want) }); err != nil {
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
		if err := writeRecord(root, Record{Name: name, ID: "demo-id", Backend: "podman"}); err != nil {
			return err
		}
		// Write and search access allow unlinking the file, but the sync
		// path cannot open the directory for reading afterwards.
		if err := os.Chmod(dir, 0300); err != nil {
			return err
		}
		removed, err := removeRecord(root, name)
		if !removed {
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
	_, err = lifecycle.Delete(t.Context(), record, options)
	var recovery *RecoveryError
	if !errors.Is(err, fs.ErrPermission) || !errors.As(err, &recovery) || recovery.Next != RetryDelete {
		t.Fatalf("delete = %v, want the record-removal error and retry command", err)
	}
	if _, err := adapter.Status(t.Context(), record.ID); !errors.Is(err, backend.ErrNotFound) {
		t.Fatalf("backend status = %v, want already deleted", err)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	lifecycle.Adapters = testAdapters(adapter)
	if _, err := lifecycle.Delete(t.Context(), record, options); err != nil {
		t.Fatalf("delete retry = %v", err)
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
			_, err = lifecycle.Delete(t.Context(), record, backend.DeleteOptions{RemoveVolumes: tc.removeVolumes})
			if !errors.Is(err, fs.ErrPermission) || !strings.Contains(err.Error(), tc.outcome) || !strings.Contains(err.Error(), "Syncing the state directory failed") {
				t.Fatalf("delete = %v, want backend outcome %q and sync error", err, tc.outcome)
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
		if err := withLock(t.Context(), dir, "demo", func(root *os.Root) error { return writeRecord(root, record) }); err == nil {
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
	listing, err := lifecycle.List(t.Context())
	if err != nil || len(listing.Sandboxes) != 1 || listing.Sandboxes[0].Record != record || len(listing.RecordErrors) != 2 {
		t.Fatalf("list = %+v, %v, want only demo and two skipped records", listing, err)
	}
	for _, problem := range listing.RecordErrors {
		if !strings.Contains(problem.Error(), "must be a regular file") {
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
	if err != nil || len(listing.RecordErrors) != 1 || listing.RecordErrors[0].Kind != unsafeFile {
		t.Errorf("hard-linked record: %+v, %v", listing, err)
	}
	if _, err := l.Create(t.Context(), "other", "podman"); err == nil || !strings.Contains(err.Error(), "hard link") {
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
