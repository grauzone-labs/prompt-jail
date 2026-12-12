package main

import (
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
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
		{"access listener on egress address", strings.Replace(valid, "127.0.0.2", "127.0.0.1", 1), 0o600, "cannot use a gateway egress address"},
		{"agent container on egress address", strings.Replace(valid, "127.0.0.3", "127.0.0.1", 1), 0o600, "cannot use a gateway egress address"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "access.json")
			if err := os.WriteFile(file, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(file, tc.mode); err != nil {
				t.Fatal(err)
			}
			_, err := readAccessFile(file, []netip.Addr{netip.MustParseAddr("127.0.0.1")})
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
		_, err := readAccessFile(file, nil)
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
