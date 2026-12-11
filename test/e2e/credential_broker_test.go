package e2e

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func brokerOptions(t *testing.T) (options []string, audit, socket string) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the gateway container uses Unix sockets on Linux")
	}
	dir, err := os.MkdirTemp("", "pj-broker-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	providers := filepath.Join(dir, "providers.json")
	audit = filepath.Join(dir, "audit.jsonl")
	socket = filepath.Join(dir, "manage.sock")
	err = os.WriteFile(providers, []byte(`[{"id":"work","kind":"github","host":"github.com","organisation":"team"}]`), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	return []string{"--broker-providers", providers, "--broker-socket", socket, "--broker-audit", audit, "--git-port", "0"}, audit, socket
}

func TestCredentialBrokerRefusesAndAuditsOtherDestinations(t *testing.T) {
	options, audit, _ := brokerOptions(t)
	g := startGateway(t, nil, options...)
	endpoint := g.endpoints["Git"]
	httpClient := &http.Client{Timeout: 5 * time.Second}
	for _, destination := range []string{"another.example/team/project.git", "github.com/other/project.git"} {
		response, err := httpClient.Get("http://" + endpoint + "/git/" + destination + "/info/refs?service=git-upload-pack")
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, response.Body)
		response.Body.Close()
		if response.StatusCode != http.StatusForbidden {
			t.Errorf("%s returned %d, want 403", destination, response.StatusCode)
		}
	}
	response, err := httpClient.Get("http://" + endpoint + "/git/unsupported.example/group/team/project.git/info/refs?service=git-upload-pack")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Errorf("unsupported repository path returned %d, want 400", response.StatusCode)
	}
	log, err := os.ReadFile(audit)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"https://another.example/team/project.git", "https://github.com/other/project.git", `"host":"unsupported.example"`} {
		if !strings.Contains(string(log), want) {
			t.Errorf("audit event for %s is missing", want)
		}
	}
}

func TestCredentialBrokerReportsMissingTokenAfterRestart(t *testing.T) {
	options, audit, socket := brokerOptions(t)
	g := startGateway(t, nil, options...)
	var fake [24]byte
	rand.Read(fake[:])
	token := hex.EncodeToString(fake[:])

	manage := func(input string, args ...string) []byte {
		t.Helper()
		cmd := exec.Command(filepath.Join(releaseBuild, fileName("prompt-jail-gateway")), append([]string{"broker"}, args...)...)
		cmd.Stdin = strings.NewReader(input)
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("management command %s failed: %v", args[0], err)
		}
		if strings.Contains(string(output), token) {
			t.Fatal("management command returned the brokered secret")
		}
		return output
	}
	assertStatus := func(want bool) {
		t.Helper()
		var status []struct {
			ID       string
			HasToken bool
		}
		output := manage("", "status", socket)
		if err := json.Unmarshal(output, &status); err != nil || len(status) != 1 || status[0].ID != "work" || status[0].HasToken != want {
			t.Fatalf("unexpected provider token status (want presence %v)", want)
		}
	}
	assertStatus(false)
	manage(token+"\n", "put", socket, "work")
	assertStatus(true)
	manage("", "delete", socket, "work")
	assertStatus(false)
	manage(token, "put", socket, "work")
	if err := g.process.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = g.process.Wait()
	startGateway(t, nil, options...)
	assertStatus(false)
	contents, err := os.ReadFile(audit)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(contents), token) {
		t.Fatal("the credential broker wrote its secret to the audit file")
	}
}
