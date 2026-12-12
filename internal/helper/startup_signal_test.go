//go:build linux && !android && (amd64 || arm64)

package helper_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/grauzone-labs/prompt-jail/internal/helper"
)

// Isolate signal handling and adoption of orphans from the test runner.
// The child controls when checks finish and when children are collected.
func inBothPlaces(t *testing.T, check func(*testing.T)) {
	t.Helper()
	const child = "PROMPT_JAIL_TEST_SUPERVISION"
	if os.Getenv(child) == t.Name() {
		check(t)
		return
	}
	name := t.Name()
	for _, where := range everyPlace {
		t.Run(where.String(), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, testProgram(), "-test.run=^"+name+"$", "-test.timeout=40s")
			cmd.SysProcAttr = where.attributes()
			cmd.Env = append(os.Environ(), child+"="+name)
			cmd.WaitDelay = time.Second
			var output bytes.Buffer
			cmd.Stdout, cmd.Stderr = &output, &output
			if err := cmd.Start(); err != nil {
				where.skipOrFail(t, err)
			}
			if err := cmd.Wait(); err != nil {
				t.Fatalf("%s: %v\n%s", name, err, output.String())
			}
		})
	}
}

// A blocked program check must not hold up the signal loop. Send enough
// signals to fill the forwarding queue if the loop has stopped reading.
func TestStopDuringStartupSkipsRemainingServices(t *testing.T) {
	inBothPlaces(t, func(t *testing.T) {
		dir := t.TempDir()
		file := servicesFile(t, dir, service(t, "first", "serve", dir), service(t, "second", "exit", "0"))
		key := writeFile(t, dir, "management.pub", newKeyPair(t).public, 0o600)
		observed := make(chan os.Signal, 1)
		signal.Notify(observed, syscall.SIGUSR1)
		defer signal.Stop(observed)

		checking, release := make(chan struct{}), make(chan struct{})
		defer close(release)
		done := make(chan error, 1)
		var output bytes.Buffer
		go func() { done <- helper.RunWithSecondCheckBlocked(file, key, checking, release, &output) }()
		select {
		case <-checking:
		case err := <-done:
			t.Fatalf("helper ended before checking the second service: %v\n%s", err, output.String())
		}
		readNote(t, dir, "ready")
		for range 64 {
			if err := syscall.Kill(os.Getpid(), syscall.SIGUSR1); err != nil {
				t.Fatal(err)
			}
			// Wait for each delivery so Linux cannot combine the signals.
			<-observed
		}
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		signals := readNote(t, dir, "signals")
		if !strings.Contains(signals, "user defined signal 1") || !strings.Contains(signals, "terminated") {
			t.Errorf("first service received %q, want SIGUSR1 and SIGTERM", signals)
		}
		if !strings.Contains(output.String(), "received SIGTERM\n") || strings.Contains(output.String(), `starting service "second"`) ||
			strings.Contains(output.String(), "management endpoint listens on ") {
			t.Errorf("helper should stop before launching the second service or serving the endpoint; output:\n%s", output.String())
		}
	})
}

func TestSlowProgramCheckDoesNotDelayListStopOrReaping(t *testing.T) {
	inBothPlaces(t, func(t *testing.T) {
		dir := t.TempDir()
		helper.CheckSlowProgram(t, helper.ServiceForTest(service(t, "database", "stubborn", dir)),
			helper.ServiceForTest(service(t, "slow", "exit", "0")), func() { readNote(t, dir, "ready") })
	})
}

func TestStopAndStartAtTheSameTimeAreEachAnsweredWithTheirOwnResult(t *testing.T) {
	inBothPlaces(t, func(t *testing.T) {
		helper.CheckStopAndStart(t, helper.ServiceForTest(service(t, "database", "exit", "0")))
	})
}

func TestStartWaitsForPreviousProcessGroup(t *testing.T) {
	inBothPlaces(t, func(t *testing.T) {
		dir := t.TempDir()
		note(dir, "leave", "")
		helper.CheckPreviousGroup(t, helper.ServiceForTest(service(t, "database", "abandon", dir)))
	})
}
