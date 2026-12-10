package e2e

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// insideCopy is set in the environment of the test runs that
// TestChangeToTheProgramRunsTheseTestsAgain starts, so that they do not start
// test runs of their own.
const insideCopy = "PROMPT_JAIL_E2E_INSIDE_COPY"

// This test guards watchSources. It copies the repository, runs one of these
// tests in the copy three times with "go test", and reads from the output
// whether Go ran the test or reused an earlier result: Go reuses the result
// while nothing changes, and must run the test again once the code of the
// program has changed.
func TestChangeToTheProgramRunsTheseTestsAgain(t *testing.T) {
	if os.Getenv(insideCopy) != "" {
		t.Skip("running inside the copy")
	}
	if testing.Short() {
		t.Skip("runs go test three times")
	}
	repository := t.TempDir()
	if err := copyFiles(repositoryRoot, repository); err != nil {
		t.Fatal(err)
	}
	goTest := func() string {
		cmd := exec.Command("go", "test", "-run", "^TestBothNamesPrintTheSameVersion$", "./test/e2e")
		cmd.Dir = repository
		// GOFLAGS is cleared so that a developer's own flags, such as
		// -count=1, do not switch off the reuse this test is about.
		cmd.Env = append(os.Environ(), insideCopy+"=1", "GOFLAGS=")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go test in the copy: %v\n%s", err, out)
		}
		return string(out)
	}

	first := goTest()
	unchanged := goTest()
	program := filepath.Join(repository, "cmd", "prompt-jail", "main.go")
	code, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, append(code, "\n// A change.\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	changed := goTest()

	if strings.Contains(first, "(cached)") {
		t.Errorf("first run reused an earlier result:\n%s", first)
	}
	if !strings.Contains(unchanged, "(cached)") {
		t.Skipf("Go reuses no test results here, so there is nothing to guard:\n%s", unchanged)
	}
	if strings.Contains(changed, "(cached)") {
		t.Errorf("run after a change to the program reused the earlier result:\n%s", changed)
	}
}

// copyFiles copies the folders and regular files below source into target,
// without Git's own files. It leaves out everything else, such as symbolic
// links, which may point nowhere or out of the repository.
func copyFiles(source, target string) error {
	return filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return ignoreMissing(err)
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		file := filepath.Join(target, relative)
		switch {
		case entry.Name() == ".git":
			// Git's own files: a folder in a clone, and in a Git worktree a
			// file that points to the folder.
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		case entry.IsDir():
			return os.MkdirAll(file, 0o755)
		case !entry.Type().IsRegular():
			return nil
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return ignoreMissing(err)
		}
		return os.WriteFile(file, content, 0o644)
	})
}

// A dangling symbolic link is what an editor's lock file is, for example
// ".#main.go" beside a file that is being edited.
func danglingLink(t *testing.T, dir string) {
	t.Helper()
	if err := os.Symlink(filepath.Join(dir, "missing"), filepath.Join(dir, ".#lock")); err != nil {
		t.Skipf("cannot create a symbolic link: %v", err)
	}
}

func TestWatchingTheSourcesSurvivesADanglingSymbolicLink(t *testing.T) {
	dir := t.TempDir()
	danglingLink(t, dir)

	if err := watch(dir); err != nil {
		t.Errorf("watch = %v, want the dangling link ignored", err)
	}
}

func TestCopyingTheRepositoryLeavesOutSymbolicLinks(t *testing.T) {
	source, target, elsewhere := t.TempDir(), t.TempDir(), t.TempDir()
	danglingLink(t, source)
	for _, file := range []string{filepath.Join(source, "kept.go"), filepath.Join(elsewhere, "outside.go")} {
		if err := os.WriteFile(file, []byte("package kept\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(elsewhere, "outside.go"), filepath.Join(source, "link.go")); err != nil {
		t.Skipf("cannot create a symbolic link: %v", err)
	}

	if err := copyFiles(source, target); err != nil {
		t.Fatalf("copyFiles = %v, want the symbolic links left out", err)
	}

	entries, err := os.ReadDir(target)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "kept.go" {
		t.Errorf("copied %v, want only kept.go", entries)
	}
}
