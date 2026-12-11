//go:build linux && !android && (amd64 || arm64)

package helper

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// TestStopDuringStartupSkipsRemainingServices runs the helper in a child
// so the test can send SIGTERM while the first launch is still in progress.
// It uses runHelper's log callback to pause startup, a seam the external
// helper tests cannot access through the command line.
func TestStopDuringStartupSkipsRemainingServices(t *testing.T) {
	const startupDirEnv = "PROMPT_JAIL_TEST_STOP_DURING_STARTUP"
	if dir := os.Getenv(startupDirEnv); dir != "" {
		runHelperUntilStartupStop(t, dir)
		return
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	command := []string{program, "run-as-service", "exit", "0"}
	content, err := json.Marshal(map[string][]declaration{"services": {
		{Name: "first", Command: command, User: account.Username},
		{Name: "second", Command: command, User: account.Username},
	}})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "services.json"), content, 0o600); err != nil {
		t.Fatal(err)
	}
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "management.pub"), ssh.MarshalAuthorizedKey(key), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, "-test.run=^TestStopDuringStartupSkipsRemainingServices$")
	cmd.Env = append(os.Environ(), startupDirEnv+"="+dir)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(stdout)
	first, err := reader.ReadString('\n')
	if err != nil || !strings.HasPrefix(first, `starting service "first"`) {
		cancel()
		cmd.Wait()
		t.Fatalf("waiting for the first service: %q, %v\n%s", first, err, stderr.String())
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		cancel()
		cmd.Wait()
		t.Fatal(err)
	}
	remaining, readErr := io.ReadAll(reader)
	if err := cmd.Wait(); err != nil || readErr != nil {
		t.Fatalf("helper exit: %v, output read: %v\n%s\n%s", err, readErr, remaining, stderr.String())
	}
	output := string(remaining)
	if !strings.Contains(output, "received SIGTERM\n") || strings.Contains(output, `starting service "second"`) ||
		strings.Contains(output, "management endpoint listens on ") {
		t.Errorf("helper should stop before launching the second service or serving the endpoint; output:\n%s%s", first, output)
	}
}

func runHelperUntilStartupStop(t *testing.T, dir string) {
	t.Helper()
	observed := make(chan os.Signal, 1)
	signal.Notify(observed, syscall.SIGTERM)
	defer signal.Stop(observed)
	parsed := options{
		servicesFile:      filepath.Join(dir, "services.json"),
		managementListen:  "127.0.0.1:0",
		managementKeyFile: filepath.Join(dir, "management.pub"),
		stopTimeout:       300 * time.Millisecond,
	}
	log := func(format string, args ...any) {
		line := fmt.Sprintf(format, args...)
		fmt.Fprintln(os.Stdout, line)
		if strings.HasPrefix(line, `starting service "first"`) {
			select {
			case <-observed:
				// Go delivers to all subscribed channels under the same lock.
				// Stop synchronizes with that lock before startup continues.
				signal.Stop(observed)
			case <-time.After(5 * time.Second):
				t.Fatal("did not receive SIGTERM during startup")
			}
		}
	}
	if err := runHelper(parsed, [2]*sink{newSink(io.Discard), newSink(io.Discard)}, log); err != nil {
		t.Fatal(err)
	}
}
