//go:build linux && !android && (amd64 || arm64)

package helper_test

import (
	"os"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/grauzone-labs/prompt-jail/internal/helper"
)

// Send twice as many signals as the helper's forwarding queue holds.
const startupBurst = 2 * helper.ForwardQueueSize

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

		pause := helper.NewProgramCheckPause("second")
		defer close(pause.Release)
		done := make(chan error, 1)
		var output strings.Builder
		go func() { done <- helper.RunWithBlockedCheck(file, key, pause, &output) }()
		select {
		case <-pause.Blocked:
		case err := <-done:
			t.Fatalf("helper ended before checking the second service: %v\n%s", err, output.String())
		}
		readNote(t, dir, "ready")
		for range startupBurst {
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

func TestStartupReportsAPanicInTheLaunchGoroutine(t *testing.T) {
	inBothPlaces(t, func(t *testing.T) {
		file := servicesFile(t, t.TempDir(), service(t, "database", "exit", "0"))
		var output strings.Builder
		err := helper.RunWithBrokenCheck(file, &output)
		if err == nil || !strings.Contains(output.String(), "internal error: made-up bug") ||
			!strings.Contains(output.String(), "Please report it") || !strings.Contains(output.String(), "prepareProcess") {
			t.Fatalf("startup error = %v, output = %q", err, output.String())
		}
	})
}

// The signal test lets the helper exit with a check still blocked. Here
// we also wait for the startup goroutine itself to finish after shutdown.
func TestStartupCheckFinishingAfterShutdownStartsNothing(t *testing.T) {
	inBothPlaces(t, func(t *testing.T) {
		file := servicesFile(t, t.TempDir(), service(t, "database", "exit", "0"))
		pause := helper.NewProgramCheckPause("database")
		s := helper.NewServiceHarness(t, file, time.Second, pause)
		done := make(chan error, 1)
		go func() { done <- s.LaunchFirstAtStartup() }()
		select {
		case <-pause.Blocked:
		case err := <-done:
			t.Fatalf("launch ended before the program check: %v", err)
		}
		s.ShutDown()
		close(pause.Release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		got := <-request(s, "service list")
		if got.stdout != `{"services":[{"name":"database","state":"stopped"}]}`+"\n" || strings.Contains(s.Log.String(), `starting service "database"`) {
			t.Fatalf("late launch after shutdown: %+v, log %q", got, s.Log.String())
		}
	})
}
