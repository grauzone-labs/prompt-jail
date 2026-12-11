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

	"github.com/grauzone-labs/prompt-jail/internal/gateway/credentialbroker"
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
	return []string{"--broker-providers", providers, "--broker-socket", socket, "--broker-audit", audit, "--broker-port", "0"}, audit, socket
}

func TestCredentialBrokerRefusesRequestsWhenAuditFileIsFull(t *testing.T) {
	options, audit, socket := brokerOptions(t)
	const line = "{\"event\":\"git-credential-use\"}\n"
	history := strings.Repeat(line, credentialbroker.AuditCredentialUseLimit/len(line))
	if err := os.WriteFile(audit, []byte(history), 0o600); err != nil {
		t.Fatal(err)
	}

	g := startGateway(t, nil, options...)
	var fake [24]byte
	rand.Read(fake[:])
	cmd := exec.CommandContext(t.Context(), filepath.Join(releaseBuild, fileName("prompt-jail-gateway")), "broker", "put", socket, "work")
	cmd.Stdin = strings.NewReader(hex.EncodeToString(fake[:]))
	if err := cmd.Run(); err != nil {
		t.Fatalf("put token: %v", err)
	}
	client := &http.Client{Timeout: 5 * time.Second}
	response, err := client.Get("http://" + g.endpoints["Git"] + "/git/github.com/team/project.git/info/refs?service=git-upload-pack")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("Git request with a full audit file returned %d, want 503", response.StatusCode)
	}
	body, err := io.ReadAll(response.Body)
	if err != nil || !strings.Contains(string(body), "could not write") {
		t.Error("response does not identify the audit failure")
	}
	info, err := os.Stat(audit)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != int64(len(history)) {
		t.Errorf("full audit file changed size to %d bytes", info.Size())
	}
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
		var status credentialbroker.BrokerStatus
		output := manage("", "status", socket)
		if err := json.Unmarshal(output, &status); err != nil || len(status.Providers) != 1 ||
			status.Providers[0].ID != "work" || status.Providers[0].HasToken != want || status.Audit.RefusalsSuppressed {
			t.Fatalf("unexpected provider token status (want presence %v)", want)
		}
	}
	assertStatus(false)
	maxLengthToken := strings.Repeat(token, 86)[:4096]
	manage(maxLengthToken+"\r\n", "put", socket, "work")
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

func TestCredentialBrokerStatusWarnsAboutRefusalSuppression(t *testing.T) {
	options, audit, socket := brokerOptions(t)
	if err := os.WriteFile(audit, []byte("{\"event\":\"git-refusals-suppressed\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	startGateway(t, nil, options...)

	got := gatewayProgram(t, "broker", "status", socket)
	var status credentialbroker.BrokerStatus
	if err := json.Unmarshal([]byte(got.stdout), &status); err != nil || !status.Audit.RefusalsSuppressed {
		t.Errorf("status did not report persisted suppression in JSON: %v", err)
	}
	if got.exitCode != 0 || !strings.Contains(got.stderr, "individual Git refusal events are suppressed") {
		t.Errorf("status did not warn about refusal suppression: %s", got)
	}
}
