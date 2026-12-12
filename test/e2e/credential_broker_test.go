package e2e

import (
	"context"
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
	const line = "{\"version\":1,\"event\":\"git-credential-use\"}\n"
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
	if err != nil || !strings.Contains(string(body), "could not write") || !strings.Contains(string(body), "run broker status") {
		t.Error("response does not identify the audit failure")
	}
	info, err := os.Stat(audit)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != int64(len(history)) {
		t.Errorf("full audit file changed size to %d bytes", info.Size())
	}

	statusOutput := gatewayProgram(t, "broker", "status", socket)
	var status credentialbroker.BrokerStatus
	if statusOutput.exitCode != 0 || json.Unmarshal([]byte(statusOutput.stdout), &status) != nil ||
		!status.Audit.CredentialUse.Exhausted ||
		!strings.Contains(statusOutput.stderr, "the audit allowance for credential use is full") {
		t.Fatalf("status did not report exhausted credential-use space: %s", statusOutput)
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
	body, readErr := io.ReadAll(response.Body)
	response.Body.Close()
	if readErr != nil || !strings.Contains(string(body), "/git/<host>/<repository-path>") {
		t.Error("missing guidance for an unsupported Git remote")
	}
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
			status.Providers[0].ID != "work" || status.Providers[0].HasToken != want || status.Audit.OtherRefusals.Exhausted {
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

func TestCredentialBrokerWarnsAtStartupBeforeAnyGitRequest(t *testing.T) {
	for _, tc := range []struct{ name, record, warning string }{
		{"unreadable", "{damaged record}", "audit file cannot be read"},
		{"exhausted", `{"version":1,"event":"git-audit-allowance-full","allowance":"destination-refusals"}`, "destination refusals is full"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			options, audit, socket := brokerOptions(t)
			if err := os.WriteFile(audit, []byte(tc.record+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			g := startGateway(t, nil, options...)
			status := gatewayProgram(t, "broker", "status", socket)
			if err := g.process.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			_ = g.process.Wait() // Wait for the stderr copy to finish.
			startup := g.process.Stderr.(*strings.Builder).String()
			if !strings.Contains(startup, tc.warning) || startup != status.stderr || strings.Contains(startup, tc.record) {
				t.Errorf("startup warning %q, want the same guidance as status %q", startup, status.stderr)
			}
		})
	}
}

func TestCredentialBrokerStatusWarnsAboutFullRefusalAllowance(t *testing.T) {
	options, audit, socket := brokerOptions(t)
	if err := os.WriteFile(audit, []byte("{\"version\":1,\"event\":\"git-audit-allowance-full\",\"allowance\":\"other-refusals\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	startGateway(t, nil, options...)

	got := gatewayProgram(t, "broker", "status", socket)
	var status credentialbroker.BrokerStatus
	if err := json.Unmarshal([]byte(got.stdout), &status); err != nil || !status.Audit.OtherRefusals.Exhausted ||
		status.Audit.DestinationRefusals.Exhausted || status.Audit.CredentialUse.Exhausted {
		t.Errorf("status did not report exhaustion marker in JSON: %v", err)
	}
	if got.exitCode != 0 || !strings.Contains(got.stderr, "the audit allowance for other refusals is full") {
		t.Errorf("status did not warn about the full refusal allowance: %s", got)
	}
}

func TestCredentialBrokerStatusWarnsBeforeCredentialUseAllowanceFills(t *testing.T) {
	options, audit, socket := brokerOptions(t)
	const line = "{\"version\":1,\"event\":\"git-credential-use\"}\n"
	history := strings.Repeat(line, (credentialbroker.AuditCredentialUseLimit*4/5)/len(line)+1)
	if err := os.WriteFile(audit, []byte(history), 0o600); err != nil {
		t.Fatal(err)
	}
	startGateway(t, nil, options...)
	got := gatewayProgram(t, "broker", "status", socket)
	var status credentialbroker.BrokerStatus
	if got.exitCode != 0 || json.Unmarshal([]byte(got.stdout), &status) != nil ||
		status.Audit.CredentialUse.Exhausted || !strings.Contains(got.stderr, "credential use is at least 80% used") {
		t.Fatalf("status did not warn before the credential-use allowance filled: %s", got)
	}
}

func TestCredentialBrokerRotatesAuditWithoutDroppingToken(t *testing.T) {
	options, audit, socket := brokerOptions(t)
	const history = "{\"version\":1,\"event\":\"git-audit-allowance-full\",\"allowance\":\"other-refusals\"}\n"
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
	refuse := func(want int) {
		t.Helper()
		res, err := client.Get("http://" + g.endpoints["Git"] + "/git/github.com")
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("malformed Git request returned %d, want %d", res.StatusCode, want)
		}
	}
	refuse(http.StatusServiceUnavailable)

	rotated := gatewayProgram(t, "broker", "rotate-audit", socket)
	if rotated.exitCode != 0 || strings.TrimSpace(rotated.stdout) != audit+".previous" {
		t.Fatalf("could not rotate the audit file: %s", rotated)
	}
	status := gatewayProgram(t, "broker", "status", socket)
	var got credentialbroker.BrokerStatus
	if status.exitCode != 0 || status.stderr != "" || json.Unmarshal([]byte(status.stdout), &got) != nil ||
		len(got.Providers) != 1 || !got.Providers[0].HasToken || !got.Audit.ArchivePending || got.Audit.OtherRefusals.Exhausted || got.Audit.OtherRefusals.Bytes == 0 || got.Audit.OtherRefusals.BlockedRequests != 0 {
		t.Fatal("rotation did not reset the audit allowance with the token still present")
	}
	blocked := gatewayProgram(t, "broker", "rotate-audit", socket)
	if blocked.exitCode != 1 || !strings.Contains(blocked.stderr, "move the previous credential broker audit file aside") {
		t.Fatalf("rotation did not report the outstanding archive: %s", blocked)
	}
	archive, err := os.ReadFile(audit + ".previous")
	if err != nil || string(archive) != history {
		t.Fatalf("previous audit file did not preserve history: %v", err)
	}
	refuse(http.StatusBadRequest)
	active, err := os.ReadFile(audit)
	if err != nil || strings.Contains(string(active), "git-audit-allowance-full") ||
		!strings.Contains(string(active), "git-audit-capacity-summary") || !strings.Contains(string(active), "git-refused-invalid") {
		t.Fatalf("active audit file did not resume individual refusal logging: %v", err)
	}

	// Model collection of the archive followed by accidental deletion of
	// the active file. The still-running gateway can recover both the data
	// and Git access without another token handover.
	if err := os.Remove(audit + ".previous"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(audit); err != nil {
		t.Fatal(err)
	}
	refuse(http.StatusServiceUnavailable)
	if recovered := gatewayProgram(t, "broker", "rotate-audit", socket); recovered.exitCode != 0 {
		t.Fatalf("recover deleted audit file: %s", recovered)
	}
	if saved, err := os.ReadFile(audit + ".previous"); err != nil || string(saved) != string(active) {
		t.Fatalf("missing records after recovery: %v", err)
	}
	status = gatewayProgram(t, "broker", "status", socket)
	var after credentialbroker.BrokerStatus
	if status.exitCode != 0 || json.Unmarshal([]byte(status.stdout), &after) != nil || after.Audit.Moved ||
		!after.Audit.ArchivePending || len(after.Providers) != 1 || !after.Providers[0].HasToken {
		t.Fatal("live recovery failed to preserve the token or report the archive")
	}
	refuse(http.StatusBadRequest)
}

func TestCredentialBrokerRecoversAnUnreadableAuditWithoutStoppingDNS(t *testing.T) {
	options, audit, socket := brokerOptions(t)
	const damaged = "{damaged record}\n"
	if err := os.WriteFile(audit, []byte(damaged), 0o600); err != nil {
		t.Fatal(err)
	}
	g := startGateway(t, []string{"allowed.example"}, options...)
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	addresses, err := g.resolver().LookupHost(ctx, "allowed.example")
	if err != nil || len(addresses) != 1 || addresses[0] != "127.0.0.1" {
		t.Fatalf("the gateway did not answer DNS while Git audit was unreadable: %v", err)
	}
	gitStatus := func() int {
		t.Helper()
		client := &http.Client{Timeout: patience}
		response, err := client.Get("http://" + g.endpoints["Git"] + "/git/github.com")
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		return response.StatusCode
	}
	if got := gitStatus(); got != http.StatusServiceUnavailable {
		t.Fatalf("unreadable audit returned %d for Git, want 503", got)
	}
	status := gatewayProgram(t, "broker", "status", socket)
	var got credentialbroker.BrokerStatus
	if status.exitCode != 0 || json.Unmarshal([]byte(status.stdout), &got) != nil ||
		!strings.Contains(got.Audit.Problem, "cannot be read") || !strings.Contains(status.stderr, "the credential broker audit file cannot be read") {
		t.Fatalf("status did not report the unreadable file: %s", status)
	}
	if rotated := gatewayProgram(t, "broker", "rotate-audit", socket); rotated.exitCode != 0 {
		t.Fatalf("could not rotate the unreadable file: %s", rotated)
	}
	if saved, err := os.ReadFile(audit + ".previous"); err != nil || string(saved) != damaged {
		t.Fatalf("rotation did not preserve the damaged file: %v", err)
	}
	if got := gitStatus(); got != http.StatusBadRequest {
		t.Fatalf("Git did not resume auditing after rotation: got %d, want 400", got)
	}
}
