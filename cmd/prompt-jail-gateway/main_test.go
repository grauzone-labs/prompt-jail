package main

import (
	"bytes"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/grauzone-labs/prompt-jail/internal/gateway"
)

type panickingOutput struct{}

func (panickingOutput) Write([]byte) (int, error) {
	panic("broken\x1b[2Joutput")
}

func TestRunReportsAnEscapedPanicAndExitsWithFailure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		args   []string
		status string
	}{
		{name: "before startup", args: []string{"--version"}},
		{
			name:   "after startup",
			args:   []string{"--listen", "127.0.0.1", "--dns-port", "0", "--tls-port", "0", "--http-port", "0"},
			status: "The gateway has stopped and forwards nothing. ",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			if code := run(tc.args, panickingOutput{}, &stderr); code != 1 {
				t.Errorf("exit code = %d, want 1", code)
			}
			want := `prompt-jail-gateway: internal error: broken\x1b[2Joutput` + "\n" + tc.status +
				"This is a bug in prompt-jail. Please report it at https://github.com/grauzone-labs/prompt-jail/issues with the lines below.\n"
			if got := stderr.String(); !strings.HasPrefix(got, want) || strings.ContainsRune(got, '\x1b') {
				t.Errorf("stderr = %q, want prefix %q and escaped details", got, want)
			}
		})
	}
}

func TestStartProblemExplainsHowToCorrectTheListenFailure(t *testing.T) {
	for _, tc := range []struct {
		name    string
		service gateway.Service
		addr    string
		err     error
		hint    string
	}{
		{
			name:    "permission denied",
			service: gateway.ServiceDNS,
			addr:    "127.0.0.1:53",
			err:     syscall.EACCES,
			hint:    "Ports below 1024 need special rights on most systems. To try the gateway out, choose other ports with --dns-port, --tls-port and --http-port.",
		},
		{
			name:    "address unavailable",
			service: gateway.ServiceDNS,
			addr:    "192.0.2.77:0",
			err:     syscall.EADDRNOTAVAIL,
			hint:    "This machine has no address 192.0.2.77. --listen takes an address that this machine or container has, such as 127.0.0.1.",
		},
		{
			name: "dedicated TCP port permission denied", service: gateway.ServiceTCPForward,
			addr: "127.0.0.1:22", err: syscall.EACCES,
			hint: "Give the gateway permission to bind this port or choose another gateway port in --forward.",
		},
		{
			name: "workstation service port in use", service: gateway.ServiceWorkstation,
			addr: "127.0.0.1:11434", err: syscall.EADDRINUSE,
			hint: "The gateway listens on the service's own port. Free it on the listen address or run the workstation service on a different port.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := &gateway.ListenError{
				Service: tc.service,
				Address: netip.MustParseAddrPort(tc.addr),
				Err:     tc.err,
			}
			_, got, ok := strings.Cut(startProblem(err), "\n")
			if !ok || got != tc.hint {
				t.Errorf("hint = %q, want %q", got, tc.hint)
			}
		})
	}
}

func TestAuditWriteFailureReportsTheCauseAndShutdown(t *testing.T) {
	var stderr bytes.Buffer
	err := &gateway.EgressAuditError{Err: errors.New("no space on volume\x1b[2J")}
	if code := reportGatewayFailure(&stderr, err); code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
	want := `prompt-jail-gateway: cannot write the outbound audit event: no space on volume\x1b[2J` + "\n" +
		"The gateway has stopped and forwards nothing.\n"
	if got := stderr.String(); got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
}

func TestAuditEventFileRejectsAnEventThatWouldExceedItsLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	file, err := openAuditEvents(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := file.Truncate(auditEventFileLimit - 2); err != nil {
		t.Fatal(err)
	}
	if n, err := file.Write([]byte("{}")); n != 2 || err != nil {
		t.Fatalf("write at the limit = %d, %v, want the complete record", n, err)
	}
	if n, err := file.Write([]byte("{}")); n != 0 || err == nil {
		t.Errorf("write beyond the limit = %d, %v, want zero bytes and an error", n, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != auditEventFileLimit {
		t.Errorf("audit file size = %d, want %d", info.Size(), auditEventFileLimit)
	}
}

func TestAuditEventFileRefusesASymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "events.jsonl")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "link")
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("cannot create a symlink: %v", err)
	}
	if file, err := openAuditEvents(path); err == nil {
		file.Close()
		t.Fatal("the gateway opened a symlink for outbound audit events")
	}
}

func TestAuditEventFileRefusesAnIncompleteLastRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	const fragment = "{}\n{\"event\":\"egr"
	first, err := openAuditEvents(path)
	if err != nil {
		t.Fatal(err)
	}
	// Leave exactly the bytes a short write would have persisted.
	_, err = first.Write([]byte(fragment))
	if closeErr := first.Close(); closeErr != nil || err != nil {
		t.Fatalf("write = %v, close = %v", err, closeErr)
	}
	file, err := openAuditEvents(path)
	if err == nil {
		file.Close()
		t.Fatal("opened an audit file ending in a partial record")
	}
	if !strings.Contains(err.Error(), "newline") || !strings.Contains(err.Error(), "move it aside") {
		t.Errorf("error = %q, want the missing newline and a recovery step", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != fragment {
		t.Errorf("audit file after refusal = %q, %v, want the original bytes", got, err)
	}
}

func TestAuditEventFileAppendsAfterCompleteRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	for _, event := range []string{"{}\n", "{\"event\":\"egress\"}\n"} {
		file, err := openAuditEvents(path)
		if err != nil {
			t.Fatal(err)
		}
		_, err = file.Write([]byte(event))
		if closeErr := file.Close(); closeErr != nil || err != nil {
			t.Fatalf("write = %v, close = %v", err, closeErr)
		}
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "{}\n{\"event\":\"egress\"}\n" {
		t.Errorf("audit file = %q, %v, want two separate records", got, err)
	}
}

func TestAuditEventFileExplainsReadPermission(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(path, []byte("{}\n"), 0o200); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(path); !errors.Is(err, os.ErrPermission) {
		t.Skip("this account can read a write-only file")
	}
	file, err := openAuditEvents(path)
	if err == nil {
		file.Close()
		t.Fatal("opened a write-only audit file")
	}
	if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), "give the gateway read and write access") {
		t.Errorf("error = %q, want a permission error explaining the required access", err)
	}
}

func TestAuditEventFileExplainsCreatePermission(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	path := filepath.Join(dir, "events.jsonl")
	file, err := openAuditEvents(path)
	if err == nil {
		file.Close()
		t.Skip("this account can create a file in a read-only directory")
	}
	if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), "create files in this directory") {
		t.Errorf("error = %q, want a permission error explaining directory access", err)
	}
}
