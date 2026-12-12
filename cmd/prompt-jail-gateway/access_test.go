package main

import (
	"bytes"
	"errors"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/grauzone-labs/prompt-jail/internal/gateway/access"
)

func TestAccessConfigurationLimitsAndDiagnostics(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the gateway access file uses Unix permission bits")
	}
	const valid = `{"listen":"127.0.0.2:7000","agent_container":"127.0.0.3"}`
	const maxSize = 65536
	atLimit := valid + strings.Repeat(" ", maxSize-len(valid))
	for _, tc := range []struct {
		name string
		body string
		mode os.FileMode
		want string
	}{
		{"at size limit", atLimit, 0o600, ""},
		{"over size limit", atLimit + " ", 0o600, "larger than 64 KiB"},
		{"shared file", valid, 0o644, "accessible only to its owner"},
		{"empty file", "", 0o600, "access configuration is empty"},
		{"whitespace only", " \n\t", 0o600, "access configuration is empty"},
		{"truncated JSON", `{"token":"private-value","listen":`, 0o600, "ends before the JSON object is complete"},
		{"malformed JSON", `{"token":"private-value", @}`, 0o600, "invalid JSON at byte"},
		{"listen as a name", strings.Replace(valid, "127.0.0.2:7000", "private-value:7000", 1), 0o600, "listen needs an IP address and port"},
		{"agent container as a name", strings.Replace(valid, "127.0.0.3", "private-value", 1), 0o600, "agent_container needs an IP address"},
		{"unknown key", `{"token":"private-value","typo":1}`, 0o600, "unknown field"},
		{"wrong token type", `{"token":{"private-value":1}}`, 0o600, "token field needs a JSON string"},
		{"wrong user-facing SSH switch type", `{"user_facing_ssh":"private-value"}`, 0o600, "user_facing_ssh field needs true or false"},
		{"route port out of range", `{"routes":{"private-value":99999}}`, 0o600, "routes field needs port numbers from 1 to 65535"},
		{"second object", valid + valid, 0o600, "one JSON object"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "access.json")
			if err := os.WriteFile(file, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(file, tc.mode); err != nil {
				t.Fatal(err)
			}
			_, err := readAccessFile(file)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want a diagnostic containing %q", err, tc.want)
			}
			if err != nil && strings.Contains(err.Error(), "private-value") {
				t.Error("configuration diagnostic exposed a token")
			}
		})
	}
}

func TestAccessConfigurationRejectsANamedPipeBeforeOpeningIt(t *testing.T) {
	mkfifo, err := exec.LookPath("mkfifo")
	if err != nil {
		t.Skip("mkfifo is unavailable")
	}
	file := filepath.Join(t.TempDir(), "access.json")
	if output, err := exec.Command(mkfifo, "-m", "600", file).CombinedOutput(); err != nil {
		t.Fatalf("creating a named pipe: %v: %s", err, output)
	}
	done := make(chan error, 1)
	go func() {
		_, err := readAccessFile(file)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "must be a regular file") {
			t.Errorf("named pipe error = %v, want a regular-file diagnostic", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reading access configuration blocked while opening a named pipe")
	}
}

type stoppedListener struct {
	done   chan struct{}
	closed bool
}

func (l *stoppedListener) Done() <-chan struct{}   { return l.done }
func (l *stoppedListener) Err() error              { return errors.New("test accept failure") }
func (l *stoppedListener) Close()                  { l.closed = true }
func (l *stoppedListener) Address() netip.AddrPort { return netip.AddrPort{} }
func (l *stoppedListener) Update(access.Config) error {
	close(l.done)
	return net.ErrClosed
}

type allowAccess struct{}

func (allowAccess) PermitsInbound() bool            { return true }
func (allowAccess) ReservesAddress(netip.Addr) bool { return false }
func (allowAccess) ReservesPort(uint16) bool        { return false }

func TestAccessReloadReportsStoppedListenerBeforeRetry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the gateway access file uses Unix permission bits")
	}
	for _, tc := range []struct {
		name             string
		missingFile      bool
		stopDuringUpdate bool
	}{
		{name: "already stopped"},
		{name: "stops during update", stopDuringUpdate: true},
		{name: "missing file", missingFile: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "access.json")
			if !tc.missingFile {
				const config = `{"listen":"127.0.0.1:0","agent_container":"127.0.0.2","token":"abcdefghijklmnopqrstuvwxyz012345"}`
				if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			// Model SIGHUP winning the select when Done is also ready,
			// or the listener failing during the reload.
			old := &stoppedListener{done: make(chan struct{})}
			if !tc.stopDuringUpdate {
				close(old.done)
			}
			inbound := inboundAccess{server: old}
			defer inbound.close()
			var stderr bytes.Buffer
			err := inbound.load(path, allowAccess{}, &stderr)
			if !old.closed || strings.Count(stderr.String(), "test accept failure") != 1 {
				t.Errorf("stopped listener closed = %v, stderr = %q", old.closed, stderr.String())
			}
			if !tc.missingFile {
				if err != nil || inbound.done() == nil || inbound.done() == old.done {
					t.Fatalf("did not reopen the listener on the same SIGHUP: %v", err)
				}
			} else if err == nil || inbound.done() != nil {
				t.Fatalf("expected a failed retry with no listener, got %v", err)
			}
		})
	}
}
