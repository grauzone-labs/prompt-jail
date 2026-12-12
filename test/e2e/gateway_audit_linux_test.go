package e2e

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func blockedStderrPipe(t *testing.T) *os.File {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reader.Close() })
	t.Cleanup(func() { writer.Close() })
	fillPipe(t, writer)
	return writer
}

func fillPipe(t *testing.T, writer *os.File) {
	t.Helper()
	size, err := unix.FcntlInt(writer.Fd(), unix.F_GETPIPE_SZ, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write(make([]byte, size)); err != nil {
		t.Fatal(err)
	}
}

func TestGatewayBoundsTheAccessAnnouncementOnReload(t *testing.T) {
	if err := watchSources(); err != nil {
		t.Fatal(err)
	}
	out, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	defer writer.Close()
	path := filepath.Join(t.TempDir(), "access.json")
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(releaseBuild, "prompt-jail-gateway"),
		"--listen", "127.0.0.1", "--dns-port", "0", "--tls-port", "0", "--http-port", "0", "--access-config", path)
	cmd.Stdout = writer
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	diagnostics := bufio.NewScanner(stderr)
	if !diagnostics.Scan() || !strings.Contains(diagnostics.Text(), "inbound access is closed") {
		t.Fatalf("missing file diagnostic = %q", diagnostics.Text())
	}
	// Egress has printed its startup lines. Drain those bytes and fill
	// stdout completely before the listener opens on SIGHUP.
	if err := out.SetReadDeadline(time.Now().Add(patience)); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(out)
	for range 4 {
		if !lines.Scan() {
			t.Fatalf("reading egress startup lines: %v", lines.Err())
		}
	}
	fillPipe(t, writer)
	writeGatewayAccess(t, path, gatewayAccessFile{
		Listen: "127.0.0.2:0", AgentContainer: "127.0.0.3", Token: testAccessToken,
	})
	if err := cmd.Process.Signal(unix.SIGHUP); err != nil {
		t.Fatal(err)
	}
	if !diagnostics.Scan() || !strings.Contains(diagnostics.Text(), "cannot announce inbound access") {
		t.Fatalf("missing stdout timeout diagnostic, got %q", diagnostics.Text())
	}
	if err := cmd.Process.Signal(unix.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("shutdown with blocked stdout: %v", err)
	}
}

func TestGatewayStopsWithBlockedInboundDiagnostic(t *testing.T) {
	// The initial file is valid. Only the rejected reload writes to the
	// full pipe. With no audit file, allowlist mode still needs a deadline.
	path := filepath.Join(t.TempDir(), "access.json")
	writeGatewayAccess(t, path, gatewayAccessFile{
		Listen: "127.0.0.2:0", AgentContainer: "127.0.0.3", Token: testAccessToken,
	})
	g := startGatewayWith(t, gatewayLaunch{address: "127.0.0.1", stderr: blockedStderrPipe(t), waitAccess: true},
		"--access-config", path)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := g.process.Process.Signal(unix.SIGHUP); err != nil {
		t.Fatal(err)
	}
	// Give the signal handler time to start the diagnostic.
	time.Sleep(100 * time.Millisecond)
	timer := time.AfterFunc(5*time.Second, func() { g.process.Process.Kill() })
	defer timer.Stop()
	if err := g.process.Process.Signal(unix.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := g.process.Wait(); err != nil {
		t.Fatalf("gateway with blocked access diagnostic failed to stop cleanly: %v", err)
	}
}

func TestGatewayProgramStopsWithBlockedAuditStderr(t *testing.T) {
	requireLoopbackNetwork(t)
	for _, action := range []string{"timeout", "SIGTERM"} {
		t.Run(action, func(t *testing.T) {
			writer := blockedStderrPipe(t)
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
			err := g.process.Wait()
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

func TestGatewayProgramExitsOnAuditFileFailureWithBlockedStderr(t *testing.T) {
	requireLoopbackNetwork(t)
	// A full file with a final newline passes startup. The first attempted
	// append fails before any connection to the workstation service.
	path := filepath.Join(t.TempDir(), "events.jsonl")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	const limit = 16 << 20
	_, err = file.WriteAt([]byte("\n"), limit-1)
	if closeErr := file.Close(); err != nil || closeErr != nil {
		t.Fatalf("prepare full file: write = %v, close = %v", err, closeErr)
	}
	agent, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 3)})
	if err != nil {
		t.Fatal(err)
	}
	defer agent.Close()
	config := filepath.Join(t.TempDir(), "access.json")
	writeGatewayAccess(t, config, gatewayAccessFile{
		Listen: "127.0.0.1:0", AgentContainer: "127.0.0.3", Token: testAccessToken,
		UserFacingSSHPort: agent.Addr().(*net.TCPAddr).AddrPort().Port(), UserFacingSSH: true,
	})
	g := startGatewayWith(t, gatewayLaunch{address: "127.0.0.2", stderr: blockedStderrPipe(t), waitAccess: true},
		"--audit-events", path, "--workstation-service", "model=192.0.2.7:11434", "--access-config", config)
	request := "CONNECT prompt-jail-ssh:22 HTTP/1.1\r\nHost: prompt-jail-ssh:22\r\nProxy-Authorization: " + basicAccess(testAccessToken) + "\r\n\r\n"
	status, tunnel := readAccessResponse(t, g.connect(t, "access"), request, http.MethodConnect)
	if status != http.StatusOK {
		t.Fatalf("opening user-facing SSH before any egress: status %d, want 200", status)
	}
	g.connect(t, "workstation service")
	if _, err := tunnel.Read(make([]byte, 1)); err != io.EOF {
		t.Errorf("user-facing SSH read after audit failure: %v, want EOF", err)
	}
	timer := time.AfterFunc(5*time.Second, func() { g.process.Process.Kill() })
	defer timer.Stop()
	if _, err := io.Copy(io.Discard, g.rest); err != nil {
		t.Fatal(err)
	}
	var exit *exec.ExitError
	if err := g.process.Wait(); !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("gateway with failed audit file and blocked stderr ended with %v, want exit code 1 within five seconds", err)
	}
}
