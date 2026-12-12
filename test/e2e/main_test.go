// Package e2e builds prompt-jail and prompt-jail-gateway, then tests them
// as subprocesses. It also checks the CLI's pjail alias. On Linux amd64 and
// arm64 it builds and tests prompt-jail-helper, the first process of the
// agent container.
package e2e

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
)

// repositoryRoot is the root of the repository, seen from this package.
var repositoryRoot = filepath.Join("..", "..")

const (
	// releaseVersion is the version the release build is stamped with.
	releaseVersion = "v1.2.3-e2e"
	// hostileVersion holds characters that a terminal obeys: an escape
	// sequence that recolours text, a character that reverses the reading
	// direction, a control character beyond ASCII, and DEL.
	hostileVersion = "v9\x1b[31m\u202e\u0085\x7f"
)

// TestMain prepares three shared builds, each with a pjail alias.
// Tests that need a specific catalogue server build their own CLI.
var (
	// releaseBuild is stamped with releaseVersion, the way a release is built.
	releaseBuild string
	// plainBuild is built the way a contributor builds it.
	plainBuild string
	// hostileBuild is stamped with hostileVersion. The version is the one
	// text in a result that a test can choose freely.
	hostileBuild string
)

// builds lists each shared build: its name, where its folder is kept, and its
// build flags.
var builds = []struct {
	name   string
	folder *string
	flags  []string
}{
	{"release", &releaseBuild, stamp(releaseVersion)},
	{"plain", &plainBuild, nil},
	{"hostile", &hostileBuild, stamp(hostileVersion)},
}

func TestMain(m *testing.M) {
	os.Exit(buildAndRun(m))
}

func buildAndRun(m *testing.M) int {
	dir, err := os.MkdirTemp("", "prompt-jail-e2e-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(dir)

	for _, b := range builds {
		*b.folder = filepath.Join(dir, b.name)
		if err := build(*b.folder, b.flags...); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	return m.Run()
}

// watchSources makes the result of these tests depend on every file of the
// repository. "go test" reuses the result of an earlier run, marked
// "(cached)", unless something the tests looked at has changed: their own
// code or a file they read. These tests reach the program's code only
// through a child process, "go build", which does not count. Without this
// walk, "go test" would reuse the earlier result after a change to the
// program.
//
// Go records what a test looks at only while tests run, not during the
// builds in TestMain. runWithStdout calls watchSources for tests that use
// it. Tests that inspect the repository or invoke the program another way,
// such as through the publication check in Bash, call it themselves.
var watchSources = sync.OnceValue(func() error { return watch(repositoryRoot) })

// watch looks at every file below root, without Git's own files.
func watch(root string) error {
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return ignoreMissing(err)
		}
		if entry.IsDir() && entry.Name() == ".git" {
			return filepath.SkipDir
		}
		_, err = os.Stat(path)
		return ignoreMissing(err)
	})
}

// ignoreMissing drops the error for a file that is not there: one that was
// deleted during the walk, or the target of a dangling symbolic link, such
// as the lock file an editor leaves beside a file. Go has recorded the path
// by then, which is all the walk is for.
func ignoreMissing(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// stamp returns the build flags that set the version of a build.
func stamp(version string) []string {
	return []string{"-ldflags", "-X github.com/grauzone-labs/prompt-jail/internal/version.release=" + version}
}

// build compiles the programs into dir and creates the CLI alias, the
// way the README does: "go build -o bin/ ./cmd/..." and then
// "ln -s prompt-jail bin/pjail".
func build(dir string, flags ...string) error {
	if err := os.Mkdir(dir, 0o755); err != nil {
		return err
	}
	if err := buildPrograms(dir, nil, flags...); err != nil {
		return err
	}
	alias := filepath.Join(dir, fileName("pjail"))
	if _, err := os.Lstat(alias); err == nil {
		// The build wrote a file called pjail. It stays, so that
		// TestPjailIsALinkToPromptJail can say what is wrong.
		return nil
	}
	return os.Symlink(fileName("prompt-jail"), alias)
}

// buildPrograms writes the commands built for the target into an existing
// directory. A nil env inherits the test runner's environment.
func buildPrograms(dir string, env []string, flags ...string) error {
	args := append([]string{"build", "-o", dir + string(filepath.Separator)}, flags...)
	args = append(args, "./cmd/...")
	cmd := exec.Command("go", args...)
	cmd.Dir = repositoryRoot
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go %q: %w\n%s", args, err, out)
	}
	return nil
}

// fileName returns the name of the file that name, the program or its alias,
// has in a build: on Windows it ends in .exe.
func fileName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// invocation is what one run of the program produced.
type invocation struct {
	stdout   string
	stderr   string
	exitCode int
}

// String shows the output quoted, so that a failing test prints control
// characters in it as escapes.
func (i invocation) String() string {
	return fmt.Sprintf("{stdout: %q, stderr: %q, exit code: %d}", i.stdout, i.stderr, i.exitCode)
}

// promptJail runs the program of the release build under its own name.
func promptJail(t *testing.T, args ...string) invocation {
	t.Helper()
	return run(t, releaseBuild, "prompt-jail", args...)
}

// helpOf runs a command of prompt-jail, given as its path of names, with --help.
func helpOf(t *testing.T, command []string) invocation {
	t.Helper()
	return promptJail(t, append(slices.Clone(command), "--help")...)
}

// run executes the program from the build in dir under name: prompt-jail or
// its alias pjail.
func run(t *testing.T, dir, name string, args ...string) invocation {
	t.Helper()
	var stdout bytes.Buffer
	result := runWithStdout(t, &stdout, dir, name, args...)
	result.stdout = stdout.String()
	return result
}

// runWithStdout executes the program from the build in dir under name, with
// the given stdout. The stdout field of the invocation it returns stays empty.
func runWithStdout(t *testing.T, stdout io.Writer, dir, name string, args ...string) invocation {
	t.Helper()
	if err := watchSources(); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd := exec.Command(filepath.Join(dir, fileName(name)), args...)
	cmd.Stdout = stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("run %s %q: %v", name, args, err)
	}
	return invocation{stderr: stderr.String(), exitCode: cmd.ProcessState.ExitCode()}
}
