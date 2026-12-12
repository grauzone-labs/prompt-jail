package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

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
		!strings.Contains(got.stderr, "permission denied. Check") || !strings.Contains(got.stderr, "parent directories") || strings.Contains(got.stderr, "openat") {
		t.Errorf("want the permission error and advice without the system call: %+v", got)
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
		for _, command := range []string{"start", "stop", "delete"} {
			got := sandboxCLI(t, dir, b, "yes\n", command, "demo")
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
	want := "chmod go-w -- '" + strings.ReplaceAll(path, "'", `'\''`) + "'"
	if got.exitCode != 1 || !strings.Contains(got.stderr, "trusted copy") || !strings.Contains(got.stderr, want) {
		t.Errorf("want a safe command for %q after verification: %s", path, got.stderr)
	}
}

func TestLockErrorPreservesTheAdapterReason(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	createTestSandbox(t, dir, fake.New("podman"))
	if err := os.Chmod(filepath.Join(dir, ".lock"), 0666); err != nil {
		t.Fatal(err)
	}
	got := sandboxCLI(t, dir, nil, "", "list", "--output", "json")
	for _, field := range []string{`"status_reason":"adapter_unavailable"`, `"status_detail":"lock_error"`, `"adapter_problem":"missing"`} {
		if got.exitCode != 0 || !strings.Contains(got.stdout, field) {
			t.Errorf("missing %s: %+v", field, got)
		}
	}
	preview := sandboxCLI(t, dir, nil, "", "delete", "demo", "--dry-run")
	if !strings.Contains(preview.stdout, "prompt-jail list --help") || !strings.Contains(preview.stdout, "unavailable") {
		t.Errorf("missing combined advice: %+v", preview)
	}
}
