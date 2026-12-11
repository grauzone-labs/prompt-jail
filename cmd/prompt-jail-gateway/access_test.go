package main

import (
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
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
		{"malformed JSON", `{"token":"private-value", @}`, 0o600, "invalid JSON at byte"},
		{"unknown key", `{"token":"private-value","typo":1}`, 0o600, "unknown field"},
		{"wrong type", `{"token":{"private-value":1}}`, 0o600, "invalid JSON value at byte"},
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
