package e2e

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestGatewayProgramStopsWithBlockedAuditStderr(t *testing.T) {
	requireLoopbackNetwork(t)
	for _, action := range []string{"timeout", "SIGTERM"} {
		t.Run(action, func(t *testing.T) {
			reader, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			defer writer.Close()
			// Leave the reader open but fill the pipe before the first event.
			size, err := unix.FcntlInt(writer.Fd(), unix.F_GETPIPE_SZ, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := writer.Write(make([]byte, size)); err != nil {
				t.Fatal(err)
			}
			g := startGatewayWith(t, gatewayLaunch{address: "127.0.0.2", stderr: writer}, "--network-mode", "full",
				"--workstation-service", "model=192.0.2.7:11434")
			// Bound both cases well before the usual ten-second test limit.
			const shutdownLimit = 5 * time.Second
			start := time.Now()
			g.connect(t, "workstation service")
			timer := time.AfterFunc(shutdownLimit, func() { g.process.Process.Kill() })
			defer timer.Stop()
			if action == "SIGTERM" {
				// Give the connection a chance to reach the blocked pipe.
				// TestShutdownSkipsQueuedAuditWrites synchronizes with Write
				// directly. Here the audit timeout can win on a slow runner.
				time.Sleep(100 * time.Millisecond)
				err := g.process.Process.Signal(unix.SIGTERM)
				if err != nil && !errors.Is(err, os.ErrProcessDone) {
					t.Fatal(err)
				}
			}
			if _, err := io.Copy(io.Discard, g.rest); err != nil {
				t.Fatal(err)
			}
			err = g.process.Wait()
			if elapsed := time.Since(start); elapsed > shutdownLimit {
				t.Fatalf("shutdown took %v, want at most %v", elapsed, shutdownLimit)
			}
			if action == "SIGTERM" && err == nil {
				return // Signal handled before the audit timeout.
			}
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 || time.Since(start) < time.Second {
				t.Fatalf("gateway with blocked stderr ended with %v, want exit code 1 after the audit timeout", err)
			}
		})
	}
}
