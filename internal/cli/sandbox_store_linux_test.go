package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
	"github.com/grauzone-labs/prompt-jail/internal/backend/fake"
)

func TestListDistinguishesStoreFailures(t *testing.T) {
	dir := t.TempDir()
	for mode, kind := range map[os.FileMode]string{0770: "unsafe_directory", 0000: "permission_denied"} {
		if mode == 0 && os.Geteuid() == 0 {
			continue
		}
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
		got := sandboxCLI(t, dir, nil, "", "list", "--output", "json")
		code := "store_unreadable"
		if kind == "unsafe_directory" {
			code = "store_unsafe"
		}
		for _, action := range []string{"create", "start", "stop", "delete"} {
			args := []string{action, "demo", "--dry-run", "--output", "json"}
			want := `"block_codes":["` + code + `"]`
			if action == "create" {
				args = append(args, "--backend", "podman")
				want = `"block_codes":["adapter_unavailable","` + code + `"]`
			}
			preview := sandboxCLI(t, dir, nil, "", args...)
			if preview.exitCode != 0 || !strings.Contains(preview.stdout, want) || !strings.Contains(got.stderr, "["+code+"]") {
				t.Errorf("preview %s and list disagree: %+v, %+v", action, preview, got)
			}
		}
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
		checkStoreError(t, got, dir, kind)
		if kind == "permission_denied" {
			summary := got.stderr
			for _, advice := range []string{"read and enter this directory", "parent directories"} {
				if !strings.Contains(summary, advice) {
					t.Errorf("missing permission advice %q in summary: %s", advice, got.stderr)
				}
			}
			if strings.Contains(summary, "open "+dir) || strings.Count(summary, dir) != 1 {
				t.Errorf("each output should name the directory once without a raw syscall: %s", got.stderr)
			}
		}
	}
}

func TestListKeepsPermissionReasonWithoutSystemCall(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read files without permission bits")
	}
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sandbox-blocked.json"), nil, 0000); err != nil {
		t.Fatal(err)
	}
	got := sandboxCLI(t, dir, nil, "", "list", "--output", "json")
	if got.exitCode != 1 || !strings.Contains(got.stderr, "Cannot read record") ||
		!strings.Contains(got.stderr, "Permission denied. Check") || !strings.Contains(got.stderr, "parent directories") || strings.Contains(got.stderr, "openat") {
		t.Errorf("want the permission error and advice without the system call: %+v", got)
	}
	for _, action := range []string{"start", "stop", "delete"} {
		preview := sandboxCLI(t, dir, nil, "", action, "blocked", "--dry-run", "--output", "json")
		if preview.exitCode != 0 || !strings.Contains(preview.stdout, `"block_codes":["permission_denied"]`) ||
			!strings.Contains(preview.stdout, "parent directories") || !strings.Contains(preview.stdout, "prompt-jail list") {
			t.Errorf("%s: want access and recheck steps: %+v", action, preview)
		}
	}
}

func TestCreateWithoutAStateLocationReportsNoNewRecord(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	got := execute([]string{"create", "demo", "--backend", "podman"})
	if got.exitCode != 1 || got.stdout != "" || !strings.Contains(got.stderr, "XDG_STATE_HOME") ||
		!strings.HasSuffix(got.stderr, "\n  No new record was created.\n") {
		t.Errorf("missing location or record outcome: %+v", got)
	}
}

func TestListExplainsMissingStateLocation(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	got := execute([]string{"list", "--output", "json"})
	checkStoreError(t, got, "", "location_unknown")
	if !strings.Contains(got.stderr, "XDG_STATE_HOME") || !strings.Contains(got.stderr, "absolute") {
		t.Errorf("missing location remedy: %s", got.stderr)
	}
}

func TestEmptyListShowsResolvedStoreForRelativeStateHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", "relative")
	got := execute([]string{"list"})
	dir := filepath.Join(home, ".local", "state", "prompt-jail", "sandboxes")
	if got.exitCode != 0 || !strings.Contains(got.stderr, "XDG_STATE_HOME") || !strings.Contains(got.stderr, dir) || !strings.Contains(got.stdout, dir) || !strings.Contains(got.stdout, "No sandboxes") {
		t.Errorf("empty list should show the path it checked: %+v", got)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("list created the state store: %v", err)
	}
}

func TestRelativeStateHomeWarningEscapesTheFallbackPath(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home\n\x1b[31m\u202e")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", "relative")
	got := execute([]string{"list", "--output", "json"})
	if got.exitCode != 0 || got.stdout != "{\"sandboxes\":[]}\n" || strings.Count(got.stderr, "\n") != 1 ||
		strings.ContainsAny(got.stderr, "\x1b\u202e") || !strings.Contains(got.stderr, `home\n\x1b[31m\u202e`) {
		t.Errorf("relative state path warning: %+v", got)
	}
}

func TestLifecycleReportsUnsafeLockWithoutExposingPaths(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private-state")
	b := fake.New("podman")
	createTestSandbox(t, dir, b)
	for _, mode := range []os.FileMode{0666, 0000} {
		if mode == 0 && os.Geteuid() == 0 {
			continue
		}
		if err := os.Chmod(filepath.Join(dir, ".lock"), mode); err != nil {
			t.Fatal(err)
		}
		for _, format := range []string{"json", "text"} {
			got := sandboxCLI(t, dir, b, "", "list", "--output", format)
			if got.exitCode != 0 || strings.Count(got.stdout, "prompt-jail list --help") != 1 || strings.Contains(got.stdout, dir) {
				t.Errorf("want one state directory lookup in %s, got %+v", format, got)
			}
		}
		created := sandboxCLI(t, dir, b, "", "create", "new", "--backend", "podman")
		if created.exitCode != 1 || created.stdout != "" || !strings.Contains(created.stderr, ".lock") ||
			!strings.Contains(created.stderr, "prompt-jail list --help") || strings.Contains(created.stderr, dir) ||
			!strings.HasSuffix(created.stderr, "\n  No new record was created.\n") {
			t.Errorf("create with lock mode %o: %+v", mode, created)
		}
		for _, command := range []string{"start", "stop", "delete"} {
			got := sandboxCLI(t, dir, b, "yes\n", command, "demo")
			if mode == 0666 && (!strings.Contains(got.stderr, "chmod go-w -- .lock") || strings.Contains(got.stderr, "trusted backup") || !strings.Contains(got.stderr, "remove group and other write access")) {
				t.Errorf("wrong recovery for a writable lock: %s", got.stderr)
			}
			if got.exitCode != 1 || strings.Contains(got.stderr, dir) || strings.Contains(got.stderr, "[y/N]") ||
				!strings.Contains(got.stderr, ".lock") || !strings.Contains(got.stderr, "prompt-jail list --help") || strings.Contains(got.stderr, "openat") {
				t.Errorf("%s with mode %o: %+v", command, mode, got)
			}
		}
	}
}

func TestUnsafeRecordExplainsHowToRemoveWriteAccess(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "user's state")
	createTestSandbox(t, dir, fake.New("podman"))
	path := filepath.Join(dir, "sandbox-demo.json")
	if err := os.Chmod(path, 0664); err != nil {
		t.Fatal(err)
	}
	got := sandboxCLI(t, dir, nil, "", "list")
	want := "chmod go-w -- 'sandbox-demo.json'"
	if got.exitCode != 1 || !strings.Contains(got.stderr, "trusted backup") || !strings.Contains(got.stderr, "verify ownership, permissions and hard links") ||
		!strings.Contains(got.stderr, want) ||
		!strings.Contains(got.stderr, "In the state directory") || strings.Count(got.stderr, dir) != 1 {
		t.Errorf("want the path once and a relative command after verification: %s", got.stderr)
	}
}

func TestCreatePreviewChecksLockEvenBeforeARecordExists(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	createTestSandbox(t, dir, fake.New("podman"))
	if err := os.Chmod(filepath.Join(dir, ".lock"), 0666); err != nil {
		t.Fatal(err)
	}
	for name, codes := range map[string]string{
		"new":  `["adapter_unavailable","lock_error"]`,
		"demo": `["adapter_unavailable","name_conflict","lock_error"]`,
	} {
		got := sandboxCLI(t, dir, nil, "", "create", name, "--backend", "podman", "--dry-run", "--output", "json")
		if got.exitCode != 0 || !strings.Contains(got.stdout, `"block_codes":`+codes) || strings.Contains(got.stdout, "prompt-jail list --help") != (name == "new") ||
			strings.Contains(got.stdout, "sandbox-demo.json") != (name == "demo") {
			t.Errorf("preview of %s: %+v", name, got)
		}
	}
}

func TestLockErrorPreservesTheAdapterReason(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	createTestSandbox(t, dir, fake.New("podman"))
	if err := os.Chmod(filepath.Join(dir, ".lock"), 0666); err != nil {
		t.Fatal(err)
	}
	row := onlyListedSandbox(t, sandboxCLI(t, dir, nil, "", "list", "--output", "json"))
	if row.StatusReason != "adapter_unavailable" || row.StatusDetail != "lock_error" || row.AdapterProblem != "missing" {
		t.Errorf("missing adapter or lock problem: %+v", row)
	}
	checkSeparateDiagnostics(t, row, "Unsafe .lock file", "unavailable in this build")
	for _, action := range []string{"start", "stop", "delete"} {
		codes := sandboxCLI(t, dir, nil, "", action, "demo", "--dry-run", "--output", "json")
		if codes.exitCode != 0 || !strings.Contains(codes.stdout, `"block_codes":["adapter_unavailable","lock_error"]`) {
			t.Errorf("preview lost one of its blockers: %+v", codes)
		}
		preview := sandboxCLI(t, dir, nil, "", action, "demo", "--dry-run")
		actual := sandboxCLI(t, dir, nil, "", action, "demo")
		if preview.exitCode != 0 || actual.exitCode != 1 {
			t.Errorf("%s: preview=%+v actual=%+v", action, preview, actual)
		}
		for _, output := range []string{preview.stdout, actual.stderr} {
			if strings.Contains(output, "prompt-jail list --help") || !strings.Contains(output, "sandbox-demo.json") || !strings.Contains(output, "unavailable") || strings.Contains(output, filepath.Join(dir, ".lock")) || strings.Contains(output, "[y/N]") {
				t.Errorf("%s missing combined advice: %s", action, output)
			}
		}
	}
	path := filepath.Join(dir, "sandbox-demo.json")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(original), "podman", "odd", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	row = onlyListedSandbox(t, sandboxCLI(t, dir, nil, "", "list", "--output", "json"))
	if row.StatusReason != "adapter_unavailable" || row.StatusDetail != "lock_error" || row.AdapterProblem != "unrecognized_backend" {
		t.Errorf("missing backend or lock problem: %+v", row)
	}
	checkSeparateDiagnostics(t, row, "Unsafe .lock file", "trusted backup")
	plain := sandboxCLI(t, dir, nil, "", "list")
	if plain.exitCode != 0 || strings.Count(plain.stdout, "trusted backup") != 1 || strings.Count(plain.stdout, "Unsafe .lock file") != 1 {
		t.Errorf("want one explanation per problem: %+v", plain)
	}
}

func TestListExplainsLockFailuresWithoutSystemPaths(t *testing.T) {
	for _, tc := range []struct{ problem, want string }{
		{"symlink", "symbolic link"},
		{"hardlink", "another hard link"},
		{"writable", "remove group and other write access"},
		{"unreadable", "permission denied"},
	} {
		t.Run(tc.problem, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "private")
			createTestSandbox(t, dir, fake.New("podman"))
			lock := filepath.Join(dir, ".lock")
			var err error
			switch tc.problem {
			case "symlink":
				if err = os.Remove(lock); err == nil {
					err = os.Symlink(filepath.Join(dir, "absent"), lock)
				}
			case "hardlink":
				err = os.Link(lock, filepath.Join(dir, "alias"))
			case "writable":
				err = os.Chmod(lock, 0666)
			case "unreadable":
				if os.Geteuid() == 0 {
					t.Skip("root can open unreadable files")
				}
				err = os.Chmod(lock, 0)
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, format := range []string{"text", "json"} {
				got := sandboxCLI(t, dir, nil, "", "list", "--output", format)
				if got.exitCode != 0 || !strings.Contains(strings.ToLower(got.stdout), tc.want) || strings.Contains(got.stdout, dir) || strings.Contains(got.stdout, "openat") {
					t.Errorf("want %q without a path or system call: %+v", tc.want, got)
				}
			}
		})
	}
}

func TestUnsafeRecordPathsDoNotSuggestRestoringDamagedData(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := fake.New("podman")
	createTestSandbox(t, dir, b)
	if err := os.Symlink("sandbox-demo.json", filepath.Join(dir, "sandbox-link.json")); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"list", "--output", "json"},
		{"start", "link", "--dry-run", "--output", "json"},
		{"start", "link"},
		{"stop", "link"},
		{"delete", "link"},
	} {
		got := sandboxCLI(t, dir, b, "", args...)
		msg := got.stdout + got.stderr
		if len(args) == 2 {
			if got.exitCode != 1 || got.stdout != "" || strings.Contains(msg, "[y/N]") {
				t.Errorf("%v should refuse without prompting: %+v", args, got)
			}
		} else if got.exitCode != 0 || !strings.Contains(got.stdout, `"unsafe_file"`) {
			t.Errorf("%v: want an unsafe file diagnostic: %+v", args, got)
		}
		if !strings.Contains(msg, "regular file") || !strings.Contains(msg, "prompt-jail does not follow symbolic links") ||
			!strings.Contains(msg, "local system administrator") || strings.Contains(msg, "record_advice") || strings.Contains(msg, "Restore") {
			t.Errorf("%v: want safe next steps without damaged-record recovery: %+v", args, got)
		}
	}
}

func TestSymlinkedVolumeReferenceIsIdentifiedAsAReference(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "volume-reference.demo.podman.original.json")
	if err := os.Symlink("missing", path); err != nil {
		t.Fatal(err)
	}
	got := sandboxCLI(t, dir, nil, "", "list", "--volume-references")
	if got.exitCode != 1 || !strings.Contains(got.stderr, "prompt-jail does not follow symbolic links") || !strings.Contains(got.stderr, "volume references, prompt-jail") {
		t.Errorf("want a link diagnostic applicable to a volume reference: %+v", got)
	}
}

func TestListingNoticesLockReplacementBetweenRows(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := fake.New("podman")
	for _, name := range []string{"before", "demo", "later"} {
		if got := sandboxCLI(t, dir, b, "", "create", name, "--backend", "podman"); got.exitCode != 0 {
			t.Fatal(got)
		}
	}
	adapter := &changeDuringStatus{Backend: b, change: func() {
		// The first row must no longer hold its lock during the status call.
		if got := sandboxCLI(t, dir, b, "", "start", "before"); got.exitCode != 0 {
			t.Fatal(got)
		}
		path := filepath.Join(dir, ".lock")
		if err := os.Rename(path, path+".old"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}}
	got := sandboxCLI(t, dir, adapter, "", "list", "--output", "json")
	var report sandboxListResult
	if err := json.Unmarshal([]byte(got.stdout), &report); err != nil || got.exitCode != 0 {
		t.Fatalf("list: %+v, %v", got, err)
	}
	if len(report.Sandboxes) != 3 || report.Sandboxes[0].Status != "running" || report.Sandboxes[2].Status != "stopped" ||
		report.Sandboxes[1].StatusDetail != "lock_error" || !strings.Contains(report.Sandboxes[1].StatusMessage, "changed") {
		t.Errorf("want one lock error between two completed checks: %s", got.stdout)
	}
}

func TestCreateHidesTemporaryRecordOperations(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	pending := filepath.Join(dir, ".pending-demo")
	if err := os.MkdirAll(pending, 0700); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(pending, "keep")
	if err := os.WriteFile(sentinel, []byte("unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	got := sandboxCLI(t, dir, fake.New("podman"), "", "create", "demo", "--backend", "podman")
	if got.exitCode != 1 || got.stdout != "" || !strings.Contains(got.stderr, `Could not write the record for sandbox "demo"`) ||
		!strings.Contains(got.stderr, "No new record was created.") || !strings.Contains(got.stderr, "not a regular file") || strings.Contains(got.stderr, "removeat") ||
		strings.Count(got.stderr, "prompt-jail list --help") != 1 ||
		strings.Contains(got.stderr, dir) || strings.Contains(got.stderr, ".pending-") {
		t.Errorf("want the write failure and cause without temporary file details: %+v", got)
	}
	if data, err := os.ReadFile(sentinel); err != nil || string(data) != "unchanged" {
		t.Errorf("unexpected change to existing directory: %q, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "sandbox-demo.json")); !os.IsNotExist(err) {
		t.Errorf("unexpected record after failed create: %v", err)
	}
}

func TestCreateShowsHowToLocateTheStateDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(dir, nil, 0600); err != nil {
		t.Fatal(err)
	}
	got := sandboxCLI(t, dir, fake.New("podman"), "", "create", "demo", "--backend", "podman")
	if got.exitCode != 1 || strings.Count(got.stderr, "prompt-jail list --help") != 1 || strings.Contains(got.stderr, dir) {
		t.Errorf("missing state directory advice: %+v", got)
	}
}

func TestListExplainsSharedLockFailureOnceInText(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := fake.New("podman")
	createTestSandbox(t, dir, b)
	if got := sandboxCLI(t, dir, b, "", "create", "other", "--backend", "podman"); got.exitCode != 0 {
		t.Fatal(got)
	}
	if err := os.Chmod(filepath.Join(dir, ".lock"), 0666); err != nil {
		t.Fatal(err)
	}
	for _, adapter := range []backend.Backend{nil, b} {
		plain := sandboxCLI(t, dir, adapter, "", "list")
		table, advice, _ := strings.Cut(plain.stdout, "\n\n")
		if plain.exitCode != 0 || strings.Count(table, "lock check failed") != 2 ||
			!strings.Contains(advice, `Rows marked "lock check failed"`) ||
			strings.Count(plain.stdout, "chmod go-w -- .lock") != 1 || strings.Count(plain.stdout, "prompt-jail list --help") != 1 ||
			(adapter == nil && strings.Count(plain.stdout, "verify the name label") != 1) {
			t.Errorf("want per-row status and one shared repair step: %+v", plain)
		}
		report := sandboxCLI(t, dir, adapter, "", "list", "--output", "json")
		if report.exitCode != 0 || strings.Count(report.stdout, "chmod go-w -- .lock") != 2 {
			t.Errorf("JSON rows must remain self-contained: %+v", report)
		}
	}
}

type permissionsAfterDelete struct {
	backend.Backend
	dir  string
	mode os.FileMode
}

func (b permissionsAfterDelete) Delete(ctx context.Context, id backend.ID, name backend.SandboxName, options backend.DeleteOptions) error {
	if err := b.Backend.Delete(ctx, id, name, options); err != nil {
		return err
	}
	return os.Chmod(b.dir, b.mode)
}

func TestDeleteReportsCompletedBackendRemovalWhenTheRecordCannotBeRemoved(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires directory permissions to be enforced")
	}
	dir := filepath.Join(t.TempDir(), "state")
	b := fake.New("podman")
	id := createTestSandbox(t, dir, b)
	t.Cleanup(func() {
		if err := os.Chmod(dir, 0700); err != nil {
			t.Error(err)
		}
	})
	got := sandboxCLI(t, dir, permissionsAfterDelete{b, dir, 0500}, "yes\n", "delete", "demo", "--volumes", "--output", "json")
	if got.exitCode != 1 || got.stdout != "" || !strings.Contains(got.stderr, "could not remove the record") ||
		!strings.Contains(got.stderr, "The sandbox and its volumes are absent from the backend") ||
		!strings.Contains(got.stderr, "prompt-jail delete demo") {
		t.Errorf("missing backend outcome or record cleanup advice: %+v", got)
	}
	if _, present := b.VolumeName(id); present {
		t.Error("backend volume was not removed")
	}
	if _, err := os.Stat(filepath.Join(dir, "sandbox-demo.json")); err != nil {
		t.Errorf("expected local record after failed removal: %v", err)
	}
}

func TestDeleteSyncFailureWarnsAgainstRetryingByName(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires directory permissions to be enforced")
	}
	for _, keep := range []bool{false, true} {
		dir := filepath.Join(t.TempDir(), "state")
		b := fake.New("podman")
		createTestSandbox(t, dir, b)
		args := []string{"delete", "demo", "--output", "json"}
		if !keep {
			args = append(args, "--volumes")
		}
		// Directory write and search access allow removal, but the
		// directory cannot be opened for syncing.
		got := sandboxCLI(t, dir, permissionsAfterDelete{b, dir, 0300}, "yes\n", args...)
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if got.exitCode != 1 || got.stdout != "" || !strings.Contains(got.stderr, "may not survive a crash") ||
			!strings.Contains(got.stderr, "no longer reserves") || !strings.Contains(got.stderr, `"prompt-jail list"`) ||
			strings.Contains(got.stderr, "prompt-jail delete demo") ||
			strings.Contains(got.stderr, "prompt-jail list --volume-references") != keep {
			t.Errorf("keep volumes %v: %s", keep, got.stderr)
		}
	}
}

type unsyncedRollback struct {
	backend.Backend
	dir string
}

func (b unsyncedRollback) Create(context.Context, backend.SandboxRequest) error {
	if err := os.Chmod(b.dir, 0300); err != nil {
		return err
	}
	return backend.ErrExists
}

func TestCreateWarnsWhenRollbackCannotSyncTheRemoval(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires directory permissions to be enforced")
	}
	dir := filepath.Join(t.TempDir(), "state")
	got := sandboxCLI(t, dir, unsyncedRollback{fake.New("podman"), dir}, "", "create", "demo", "--backend", "podman")
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if got.exitCode != 1 || got.stdout != "" || !strings.Contains(got.stderr, "may not survive a crash") ||
		!strings.Contains(got.stderr, "no longer reserves") || !strings.Contains(got.stderr, `"prompt-jail list"`) ||
		strings.Contains(got.stderr, "No new record") {
		t.Errorf("missing rollback recovery: %s", got.stderr)
	}
}
