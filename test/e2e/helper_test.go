//go:build linux && !android && (amd64 || arm64)

package e2e

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// The build writes a second program beside prompt-jail: prompt-jail-helper,
// the first process in the agent container of a sandbox. These tests run
// where the helper is built, on Linux amd64 and arm64. The tests in
// internal/helper cover what the helper does. These check the built program.

// helperProgram returns the path of the helper in the release build.
func helperProgram(t *testing.T) string {
	t.Helper()
	if err := watchSources(); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(releaseBuild, "prompt-jail-helper")
}

func TestHelperIsBuiltWithTheVersionOfPromptJail(t *testing.T) {
	out, err := exec.Command(helperProgram(t), "--version").CombinedOutput()

	if want := "prompt-jail-helper " + releaseVersion + "\n"; err != nil || string(out) != want {
		t.Errorf("prompt-jail-helper --version = %q, %v, want %q", out, err, want)
	}
	if cli := promptJail(t, "version"); cli.stdout != "prompt-jail "+releaseVersion+"\n" {
		t.Errorf("prompt-jail version = %v, want the same version %s", cli, releaseVersion)
	}
}

// The version is text that the helper did not write itself; see
// TestResultCannotSteerTheTerminal.
func TestHelperVersionCannotSteerTheTerminal(t *testing.T) {
	if err := watchSources(); err != nil {
		t.Fatal(err)
	}

	out, err := exec.Command(filepath.Join(hostileBuild, "prompt-jail-helper"), "--version").CombinedOutput()

	if want := `prompt-jail-helper v9\x1b[31m\u202e\u0085\x7f` + "\n"; err != nil || string(out) != want {
		t.Errorf("prompt-jail-helper --version = %q, %v, want %q", out, err, want)
	}
}

func TestHelperRefusesACommandLineItDoesNotUnderstand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(helperProgram(t), "--colour")
	cmd.Stdout, cmd.Stderr = &stdout, &stderr

	cmd.Run()

	got := invocation{stdout: stdout.String(), stderr: stderr.String(), exitCode: cmd.ProcessState.ExitCode()}
	want := invocation{
		stderr:   `prompt-jail-helper: unknown option "--colour"` + "\n" + `Run "prompt-jail-helper --help" for usage.` + "\n",
		exitCode: 2,
	}
	if got != want {
		t.Errorf("prompt-jail-helper --colour = %v, want %v", got, want)
	}
}

// The built helper supervises a service and ends when it is told to. The
// service is prompt-jail itself, which prints its version and ends.
func TestHelperSupervisesAServiceUntilItIsToldToEnd(t *testing.T) {
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	services, err := json.Marshal(map[string]any{"services": []map[string]any{{
		"name":    "version",
		"command": []string{filepath.Join(releaseBuild, "prompt-jail"), "version"},
		"user":    account.Username,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "services.json")
	if err := os.WriteFile(file, services, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr output
	cmd := exec.Command(helperProgram(t), "--services", file)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() {
		cmd.Wait()
		close(ended)
	}()
	t.Cleanup(func() {
		cmd.Process.Kill()
		<-ended
	})
	const ended0 = `prompt-jail-helper: service "version" ended with exit code 0` + "\n"
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(stderr.String(), ended0); {
		if time.Now().After(deadline) {
			t.Fatalf("the helper did not report the end of its service; it printed:\n%s", stderr.String())
		}
		time.Sleep(5 * time.Millisecond)
	}

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}

	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Fatalf("the helper did not end after SIGTERM; it printed:\n%s", stderr.String())
	}
	if code := cmd.ProcessState.ExitCode(); code != 0 {
		t.Errorf("the helper ended with exit code %d, want 0; it printed:\n%s", code, stderr.String())
	}
	// The service writes to the stdout of the helper.
	if want := "prompt-jail " + releaseVersion + "\n"; stdout.String() != want {
		t.Errorf("the helper passed on %q from its service, want %q", stdout.String(), want)
	}
}

// output collects what a running process prints, for a reader in another
// goroutine.
type output struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.String()
}
