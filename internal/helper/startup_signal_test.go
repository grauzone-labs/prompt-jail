//go:build linux && !android && (amd64 || arm64)

package helper

import (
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
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// A blocked program check must not hold up the signal loop. Send enough
// signals to fill the forwarding queue if the loop has stopped reading.
func TestStopDuringStartupSkipsRemainingServices(t *testing.T) {
	const startupDirEnv = "PROMPT_JAIL_TEST_STOP_DURING_STARTUP"
	if dir := os.Getenv(startupDirEnv); dir != "" {
		runHelperUntilStartupStop(t, dir)
		return
	}
	dir := t.TempDir()
	first := testService(t, "first", "serve", dir)
	second := testService(t, "second", "exit", "0")
	content, err := json.Marshal(map[string][]declaration{"services": {first, second}})
	if err != nil {
		t.Fatal(err)
	}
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
	cmd := exec.CommandContext(ctx, first.Command[0], "-test.run=^TestStopDuringStartupSkipsRemainingServices$")
	cmd.Env = append(os.Environ(), startupDirEnv+"="+dir)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("helper exit: %v\n%s", err, output)
	}
	signals, err := os.ReadFile(filepath.Join(dir, "signals"))
	if err != nil || !bytes.Contains(signals, []byte("user defined signal 1")) || !bytes.Contains(signals, []byte("terminated")) {
		t.Errorf("first service received %q, want SIGUSR1 and SIGTERM: %v\n%s", signals, err, output)
	}
	if !bytes.Contains(output, []byte("received SIGTERM\n")) || bytes.Contains(output, []byte(`starting service "second"`)) ||
		bytes.Contains(output, []byte("management endpoint listens on ")) {
		t.Errorf("helper should stop before launching the second service or serving the endpoint; output:\n%s", output)
	}
}

func runHelperUntilStartupStop(t *testing.T, dir string) {
	t.Helper()
	observed := make(chan os.Signal, 1)
	signal.Notify(observed, syscall.SIGUSR1)
	defer signal.Stop(observed)
	parsed := options{
		servicesFile:      filepath.Join(dir, "services.json"),
		managementListen:  "127.0.0.1:0",
		managementKeyFile: filepath.Join(dir, "management.pub"),
		stopTimeout:       3 * time.Second,
	}
	log := func(format string, args ...any) { fmt.Printf(format+"\n", args...) }
	checks := 0
	check := func(path string) error {
		checks++
		if checks == 1 {
			return checkProgram(path)
		}
		for {
			if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
				break
			}
			time.Sleep(time.Millisecond)
		}
		for range 64 {
			if err := syscall.Kill(os.Getpid(), syscall.SIGUSR1); err != nil {
				return err
			}
			// Wait for each delivery so Linux cannot combine the signals.
			<-observed
		}
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			return err
		}
		// The child must exit even if the check never returns.
		select {}
	}
	if err := runHelper(parsed, [2]*sink{newSink(io.Discard), newSink(io.Discard)}, log, check); err != nil {
		t.Fatal(err)
	}
}
