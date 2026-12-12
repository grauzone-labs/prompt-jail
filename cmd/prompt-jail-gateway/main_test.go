package main

import (
	"bytes"
	"crypto/x509"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/grauzone-labs/prompt-jail/internal/gateway"
)

func TestGatewayTrustsFallbackRootsWithoutSystemCertificates(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the binary-only gateway image runs on Linux")
	}
	const child = "PROMPT_JAIL_TEST_FALLBACK_ROOTS"
	if os.Getenv(child) == "1" {
		roots, err := x509.SystemCertPool()
		if err != nil || roots == nil || roots.Equal(x509.NewCertPool()) {
			t.Fatalf("the gateway did not load fallback roots: %v", err)
		}
		return
	}
	// Go initializes its root store at process startup. Run a child with
	// the default certificate file and directories replaced by empty paths.
	t.Setenv("SSL_CERT_FILE", filepath.Join(t.TempDir(), "no-certificates.pem"))
	t.Setenv("SSL_CERT_DIR", t.TempDir())
	t.Setenv(child, "1")
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestGatewayTrustsFallbackRootsWithoutSystemCertificates$")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("checking the gateway's fallback roots: %v\n%s", err, output)
	}
}

func TestReadProvidersRejectsAnOversizeFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "providers.json")
	const provider = `[{"id":"work","kind":"github","host":"github.com","organisation":"team"}]`
	boundary := provider + strings.Repeat(" ", (1<<20)-len(provider))
	if err := os.WriteFile(path, []byte(boundary), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readProviders(path); err != nil {
		t.Fatalf("provider file at the limit: %v", err)
	}
	if err := os.WriteFile(path, []byte(boundary+" "), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readProviders(path); err == nil {
		t.Fatal("read an oversize provider file")
	}
}

func TestReadProvidersExplainsConfigurationErrors(t *testing.T) {
	for _, tt := range []struct {
		name, input, want string
	}{
		{"unknown-field", `[{"organization":"team"}]`, "id, kind, host and organisation"},
		{"host-is-url", `[{"id":"work","host":"https://github.com"}]`, "without a scheme, port or path"},
		{"unsupported-kind", `[{"id":"work","kind":"gitlab","host":"gitlab.com","organisation":"team"}]`, "unsupported Git provider kind"},
		{"kind-mismatch", `[{"id":"work","kind":"github-enterprise","host":"github.com","organisation":"team"}]`, "must be github"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "providers.json")
			if err := os.WriteFile(path, []byte(tt.input), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := readProviders(path); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("provider file error %v, want %q", err, tt.want)
			}
		})
	}
}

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
		name string
		addr string
		err  error
		hint string
	}{
		{
			name: "permission denied",
			addr: "127.0.0.1:53",
			err:  syscall.EACCES,
			hint: "Ports below 1024 need special rights on most systems. To try the gateway out, choose other ports with --dns-port, --tls-port and --http-port.",
		},
		{
			name: "address unavailable",
			addr: "192.0.2.77:0",
			err:  syscall.EADDRNOTAVAIL,
			hint: "This machine has no address 192.0.2.77. --listen takes an address that this machine or container has, such as 127.0.0.1.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := &gateway.ListenError{
				Service: gateway.ServiceDNS,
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
