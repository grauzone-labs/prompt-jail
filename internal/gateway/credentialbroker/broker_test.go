package credentialbroker_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/grauzone-labs/prompt-jail/internal/gateway"
	"github.com/grauzone-labs/prompt-jail/internal/gateway/credentialbroker"
)

func TestGitUsesTheCurrentTokenForEachConnectedProvider(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal("git is required to exercise clone, fetch and push")
	}
	cases := []struct {
		provider credentialbroker.Provider
		repo     string
	}{
		{credentialbroker.Provider{ID: "cloud", Kind: "github", Host: "github.com", Organisation: "team"}, "/team/project.git"},
		{credentialbroker.Provider{ID: "enterprise", Kind: "github-enterprise", Host: "git.example", Organisation: "team"}, "/team/project.git"},
		{credentialbroker.Provider{ID: "azure", Kind: "azure-devops", Host: "dev.azure.com", Organisation: "team"}, "/TEAM/Project%20%28West%29/_git/Repo%20%26%20Tools%27"},
		{credentialbroker.Provider{ID: "azure-legacy", Kind: "azure-devops", Host: "team.visualstudio.com", Organisation: "team"}, "/_git/Repo%20Name"},
		{credentialbroker.Provider{ID: "azure-legacy-collection", Kind: "azure-devops", Host: "team.visualstudio.com", Organisation: "team"}, "/DefaultCollection/Project/_git/Repo"},
	}
	for _, tc := range cases {
		t.Run(tc.provider.ID, func(t *testing.T) {
			dir := t.TempDir()
			wantPath, err := url.PathUnescape(tc.repo)
			if err != nil {
				t.Fatal(err)
			}
			cgiRoot := filepath.Join(dir, "server")
			bare := filepath.Join(cgiRoot, "project.git")
			gitRun(t, git, dir, "init", "--bare", bare)
			gitRun(t, git, bare, "config", "http.receivepack", "true")
			backend := &cgi.Handler{
				Path: git, Args: []string{"http-backend"}, Dir: cgiRoot,
				Env: []string{"GIT_PROJECT_ROOT=" + cgiRoot, "GIT_HTTP_EXPORT_ALL=1"},
			}
			var wantToken atomic.Value
			first, rotated := fakePAT(), fakePAT()
			wantToken.Store(first)
			var authenticated atomic.Int32
			upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				user, token, ok := r.BasicAuth()
				if !ok || user == "" || token != wantToken.Load().(string) {
					http.Error(w, "missing or incorrect broker authorization", http.StatusUnauthorized)
					return
				}
				if r.Host != tc.provider.Host || !strings.HasPrefix(r.URL.Path, wantPath+"/") {
					http.Error(w, "unexpected repository", http.StatusNotFound)
					return
				}
				if r.Header.Get("Cookie") != "" || r.Header.Get("X-Forwarded-Host") != "" ||
					!strings.HasPrefix(r.Header.Get("Accept"), "application/x-git-") || !strings.HasPrefix(r.UserAgent(), "git/") {
					http.Error(w, "unexpected headers", http.StatusBadRequest)
					return
				}
				authenticated.Add(1)
				r.URL.Path = "/project.git/" + strings.TrimPrefix(r.URL.Path, wantPath+"/")
				r.URL.RawPath = ""
				backend.ServeHTTP(w, r)
			})
			b := startBroker(t, tc.provider, tc.provider.Host, upstream, "")
			repoURL := b.gitURL + "/git/" + tc.provider.Host + tc.repo

			b.manage(t, http.MethodPut, tc.provider.ID, first)
			working := filepath.Join(dir, "working")
			gitRun(t, git, dir, "clone", repoURL, working)
			gitRun(t, git, working, "checkout", "-b", "broker-test")
			gitRun(t, git, working, "-c", "user.name=Broker Test", "-c", "user.email=broker@example.test",
				"commit", "--allow-empty", "-m", "broker test")
			gitRun(t, git, working, "push", "origin", "broker-test")

			wantToken.Store(rotated)
			b.manage(t, http.MethodPut, tc.provider.ID, rotated)
			second := filepath.Join(dir, "second")
			gitRun(t, git, dir, "clone", "-b", "broker-test", repoURL, second)
			gitRun(t, git, second, "fetch", "origin", "broker-test")
			_, got := b.request(t, http.MethodGet, repoURL+"/info/refs?service=git-upload-pack", nil)
			if got != http.StatusOK {
				t.Errorf("after rotation got %d, want 200", got)
			}
			beforeWithdrawal := authenticated.Load()
			b.manage(t, http.MethodDelete, tc.provider.ID, "")
			body, got := b.request(t, http.MethodGet, repoURL+"/info/refs?service=git-upload-pack", nil)
			if got != http.StatusServiceUnavailable || !strings.Contains(body, "holds no token") || !strings.Contains(body, "broker put") ||
				authenticated.Load() != beforeWithdrawal {
				t.Errorf("withdrawal reached the upstream or failed to report the missing token (status %d)", got)
			}
		})
	}
}

func TestBrokerRefusesPushesOutsideAzureScope(t *testing.T) {
	tests := []struct {
		host        string
		destination string
	}{
		{"dev.azure.com", "dev.azure.com/another-team/Project/_git/Repo"},
		{"team.visualstudio.com", "another-team.visualstudio.com/DefaultCollection/Project/_git/Repo"},
	}
	for _, tt := range tests {
		t.Run(tt.host, func(t *testing.T) {
			provider := credentialbroker.Provider{ID: "work", Kind: "azure-devops", Host: tt.host, Organisation: "team"}
			var reached atomic.Bool
			audit := filepath.Join(t.TempDir(), "audit.jsonl")
			b := startBroker(t, provider, tt.host, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				reached.Store(true)
			}), audit)
			b.manage(t, http.MethodPut, provider.ID, fakePAT())
			request, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
				b.gitURL+"/git/"+tt.destination+"/git-receive-pack", strings.NewReader("0000"))
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Content-Type", "application/x-git-receive-pack-request")
			res, err := b.client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != http.StatusForbidden || reached.Load() {
				t.Errorf("push outside scope returned %d and reached provider %v", res.StatusCode, reached.Load())
			}
			events, err := os.ReadFile(audit)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(events), `"event":"git-refused-destination"`) ||
				!strings.Contains(string(events), `"destination":"https://`+tt.destination+`"`) {
				t.Error("audit does not identify the refused Azure destination")
			}
		})
	}
}

func TestBrokerDoesNotForwardProviderRedirectsOrErrorDetails(t *testing.T) {
	provider := credentialbroker.Provider{ID: "cloud", Kind: "github", Host: "github.com", Organisation: "team"}
	token := fakePAT()
	var calls atomic.Int32
	upstream := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Location", "https://redirect.example/"+token)
		w.Header().Set("Set-Cookie", "provider="+token)
		http.Error(w, token, http.StatusTemporaryRedirect)
	})
	audit := filepath.Join(t.TempDir(), "audit.jsonl")
	b := startBroker(t, provider, provider.Host, upstream, audit)
	b.manage(t, http.MethodPut, provider.ID, token)
	path := "/git/github.com/team/project.git/info/refs?service=git-upload-pack"
	body, got := b.request(t, http.MethodGet, b.gitURL+path, nil)
	if got != http.StatusBadGateway || strings.Contains(body, token) || calls.Load() != 1 {
		t.Fatalf("provider redirect went outside the broker's Git response (status %d)", got)
	}
	events, err := os.ReadFile(audit)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(events), token) || !strings.Contains(string(events), `"event":"git-credential-use"`) {
		t.Fatal("credential use audit is missing or contains the token")
	}
}

func TestBrokerChecksProviderTLSIdentity(t *testing.T) {
	provider := credentialbroker.Provider{ID: "cloud", Kind: "github", Host: "github.com", Organisation: "team"}
	var calls atomic.Int32
	b := startBroker(t, provider, "another.example", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		calls.Add(1)
	}), "")
	b.manage(t, http.MethodPut, provider.ID, fakePAT())
	path := "/git/github.com/team/project.git/info/refs?service=git-upload-pack"
	body, got := b.request(t, http.MethodGet, b.gitURL+path, nil)
	if got != http.StatusBadGateway || calls.Load() != 0 {
		t.Fatalf("credential reached a server with the wrong TLS name (status %d)", got)
	}
	status, err := b.management.Status(t.Context())
	if err != nil || len(status.Providers) != 1 || status.Providers[0].LastResult != "certificate-rejected" ||
		!strings.Contains(body, "could not verify the Git provider certificate") {
		t.Fatalf("status did not identify the provider certificate error: %v", err)
	}
}

func TestBrokerReportsAccessRejectionForTheCurrentToken(t *testing.T) {
	provider := credentialbroker.Provider{ID: "cloud", Kind: "github", Host: "github.com", Organisation: "team"}
	token := fakePAT()
	b := startBroker(t, provider, provider.Host, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, token, http.StatusUnauthorized)
	}), "")
	b.manage(t, http.MethodPut, provider.ID, token)
	body, got := b.request(t, http.MethodGet, b.gitURL+"/git/github.com/team/project.git/info/refs?service=git-upload-pack", nil)
	if got != http.StatusBadGateway || strings.Contains(body, token) || !strings.Contains(body, "denied access") || !strings.Contains(body, "broker status") {
		t.Fatal("authentication failure did not produce safe access guidance")
	}
	status, err := b.management.Status(t.Context())
	if err != nil || len(status.Providers) != 1 || !status.Providers[0].HasToken || status.Providers[0].LastResult != "access-rejected" {
		t.Fatalf("private status did not report access rejection: %v", err)
	}
	b.manage(t, http.MethodPut, provider.ID, fakePAT())
	status, err = b.management.Status(t.Context())
	if err != nil || len(status.Providers) != 1 || !status.Providers[0].HasToken || status.Providers[0].LastResult != "" {
		t.Fatalf("new token inherited the previous provider result: %v", err)
	}
}

func TestBrokerRefusesToUseATokenWithoutAnAuditEvent(t *testing.T) {
	provider := credentialbroker.Provider{ID: "cloud", Kind: "github", Host: "github.com", Organisation: "team"}
	var calls atomic.Int32
	audit, _ := seedAudit(t, "git-credential-use", credentialbroker.AuditCredentialUseLimit)
	b := startBroker(t, provider, provider.Host, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		calls.Add(1)
	}), audit)
	b.manage(t, http.MethodPut, provider.ID, fakePAT())
	path := "/git/github.com/team/project.git/info/refs?service=git-upload-pack"
	_, got := b.request(t, http.MethodGet, b.gitURL+path, nil)
	if got != http.StatusServiceUnavailable || calls.Load() != 0 {
		t.Fatalf("credential use without audit returned %d and reached provider %d times", got, calls.Load())
	}
}

func TestBrokerReservesAuditSpaceForScopeRefusalsAndCredentialUse(t *testing.T) {
	provider := credentialbroker.Provider{ID: "cloud", Kind: "github", Host: "github.com", Organisation: "team"}
	audit, startSize := seedAudit(t, "git-refused-invalid", credentialbroker.AuditOtherRefusalLimit-256)
	b := startBroker(t, provider, provider.Host, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
	}), audit)
	b.manage(t, http.MethodPut, provider.ID, fakePAT())

	const gitRefs = "/project.git/info/refs?service=git-upload-pack"
	for _, host := range []string{"github.com", "different.example"} {
		_, status := b.request(t, http.MethodGet, b.gitURL+"/git/"+host, nil)
		if status != http.StatusServiceUnavailable {
			t.Errorf("malformed request with a full allowance returned %d, want 503", status)
		}
	}
	_, status := b.request(t, http.MethodGet, b.gitURL+"/git/github.com/other"+gitRefs, nil)
	if status != http.StatusForbidden {
		t.Errorf("scope refusal returned %d, want 403", status)
	}
	_, status = b.request(t, http.MethodGet, b.gitURL+"/git/github.com/team"+gitRefs, nil)
	if status != http.StatusOK {
		t.Errorf("brokered Git returned %d after the refusal ceiling, want 200", status)
	}
	management, err := b.management.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	usage := management.Audit
	if !usage.OtherRefusals.Exhausted || usage.DestinationRefusals.Exhausted || usage.CredentialUse.Exhausted ||
		usage.OtherRefusals.Bytes <= int64(startSize) || usage.CredentialUse.Bytes == 0 {
		t.Errorf("unexpected audit usage after reaching capacity: %+v", usage)
	}
	events, err := os.ReadFile(audit)
	if err != nil {
		t.Fatal(err)
	}
	added := string(events[min(len(events), startSize):])
	if strings.Count(added, `"event":"git-audit-allowance-full"`) != 1 ||
		strings.Contains(added, `"event":"git-refused-invalid"`) ||
		!strings.Contains(added, `"event":"git-refused-destination"`) ||
		!strings.Contains(added, `"event":"git-credential-use"`) {
		t.Errorf("unexpected audit events after the refusal ceiling: %q", added)
	}
}

func TestBrokerAuditsRefusalsAfterCredentialUseHistory(t *testing.T) {
	provider := credentialbroker.Provider{ID: "cloud", Kind: "github", Host: "github.com", Organisation: "team"}
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	const row = "{\"version\":1,\"event\":\"git-credential-use\"}\n"
	history := strings.Repeat(row, (4<<20)/len(row)+1)
	if err := os.WriteFile(path, []byte(history), 0o600); err != nil {
		t.Fatal(err)
	}

	b := startBroker(t, provider, provider.Host, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("unconnected organisation reached the provider")
	}), path)
	_, status := b.request(t, http.MethodGet,
		b.gitURL+"/git/github.com/other/project.git/info/refs?service=git-upload-pack", nil)
	if status != http.StatusForbidden {
		t.Errorf("refusal returned %d, want 403", status)
	}
	file, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	added, ok := strings.CutPrefix(string(file), history)
	if !ok || !strings.Contains(added, `"event":"git-refused-destination"`) ||
		!strings.Contains(added, `"destination":"https://github.com/other/project.git"`) {
		t.Error("credential-use history consumed the refusal's audit allowance")
	}
}

func TestBrokerAuditsScopeRefusalsAfterInvalidRequestHistory(t *testing.T) {
	provider := credentialbroker.Provider{ID: "cloud", Kind: "github", Host: "github.com", Organisation: "team"}
	path, previousSize := seedAudit(t, "git-refused-invalid", credentialbroker.AuditOtherRefusalLimit)
	b := startBroker(t, provider, provider.Host, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("unconnected organisation reached the provider")
	}), path)
	_, status := b.request(t, http.MethodGet,
		b.gitURL+"/git/github.com/other/project.git/info/refs?service=git-upload-pack", nil)
	if status != http.StatusForbidden {
		t.Errorf("refusal returned %d, want 403", status)
	}
	file, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	added := string(file[min(len(file), previousSize):])
	if !strings.Contains(added, `"event":"git-refused-destination"`) ||
		!strings.Contains(added, `"destination":"https://github.com/other/project.git"`) {
		t.Error("invalid requests consumed the out-of-scope refusal's audit allowance")
	}
}

func TestBrokerReturnsAuditFailureWhenItCannotRecordDestinationRefusal(t *testing.T) {
	provider := credentialbroker.Provider{ID: "cloud", Kind: "github", Host: "github.com", Organisation: "team"}
	path, previousSize := seedAudit(t, "git-refused-destination", credentialbroker.AuditDestinationRefusalLimit-256)
	b := startBroker(t, provider, provider.Host, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("unconnected organisation reached the provider")
	}), path)
	body, status := b.request(t, http.MethodGet,
		b.gitURL+"/git/github.com/other/project.git/info/refs?service=git-upload-pack", nil)
	if status != http.StatusServiceUnavailable || !strings.Contains(body, "could not write") {
		t.Fatalf("scope refusal with a full allowance returned %d, want audit failure (503)", status)
	}
	_, status = b.request(t, http.MethodGet,
		b.gitURL+"/git/github.com/another/project.git/info/refs?service=git-upload-pack", nil)
	if status != http.StatusServiceUnavailable {
		t.Fatalf("later request at capacity returned %d, want 503", status)
	}
	snapshot, err := b.management.Status(t.Context())
	if err != nil || snapshot.Audit.DestinationRefusals.BlockedRequests != 2 ||
		snapshot.Audit.OtherRefusals.BlockedRequests != 0 || snapshot.Audit.CredentialUse.BlockedRequests != 0 {
		t.Fatalf("requests blocked by audit capacity were not counted separately: %+v, %v", snapshot.Audit, err)
	}
	file, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	added := string(file[min(len(file), previousSize):])
	if !strings.Contains(added, `"event":"git-audit-allowance-full"`) ||
		!strings.Contains(added, `"allowance":"destination-refusals"`) {
		t.Error("the full destination-refusal allowance was not recorded")
	}
	if _, err := b.management.RotateAudit(t.Context()); err != nil {
		t.Fatal(err)
	}
	snapshot, err = b.management.Status(t.Context())
	if err != nil || snapshot.Audit.DestinationRefusals.BlockedRequests != 0 {
		t.Fatalf("rotation did not reset the count: %+v, %v", snapshot.Audit, err)
	}
}

func TestBrokerAuditsOversizeAzureNamesWithoutThePath(t *testing.T) {
	provider := credentialbroker.Provider{ID: "azure", Kind: "azure-devops", Host: "dev.azure.com", Organisation: "team"}
	audit := filepath.Join(t.TempDir(), "audit.jsonl")
	b := startBroker(t, provider, provider.Host, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("oversize repository reached the provider")
	}), audit)
	path := "/git/dev.azure.com/team/Project/_git/" + strings.Repeat("a", 65) + "/info/refs?service=git-upload-pack"
	_, status := b.request(t, http.MethodGet, b.gitURL+path, nil)
	if status != http.StatusBadRequest {
		t.Errorf("oversize repository returned %d, want 400", status)
	}
	events, err := os.ReadFile(audit)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(events), `"event":"git-refused-invalid"`) ||
		!strings.Contains(string(events), `"host":"dev.azure.com"`) ||
		strings.Contains(string(events), `"destination"`) {
		t.Error("oversize repository audit should report only the validated host")
	}
}

func TestBrokerRefusesOversizeProviderHeaders(t *testing.T) {
	provider := credentialbroker.Provider{ID: "cloud", Kind: "github", Host: "github.com", Organisation: "team"}
	b := startBroker(t, provider, provider.Host, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		w.Header().Set("X-Example", strings.Repeat("a", 70<<10))
	}), "")
	b.manage(t, http.MethodPut, provider.ID, fakePAT())
	_, status := b.request(t, http.MethodGet, b.gitURL+"/git/github.com/team/project.git/info/refs?service=git-upload-pack", nil)
	if status != http.StatusBadGateway {
		t.Errorf("oversize provider headers returned %d, want 502", status)
	}
}

func TestBrokerRejectsOversizeManagementToken(t *testing.T) {
	provider := credentialbroker.Provider{ID: "cloud", Kind: "github", Host: "github.com", Organisation: "team"}
	b := startBroker(t, provider, provider.Host, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("request reached provider after rejected handover")
	}), "")
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, "http://gateway/providers/cloud", strings.NewReader(strings.Repeat("a", 4097)))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := b.socket.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("oversize handover returned %d, want 400", resp.StatusCode)
	}
	_, status := b.request(t, http.MethodGet, b.gitURL+"/git/github.com/team/project.git/info/refs?service=git-upload-pack", nil)
	if status != http.StatusServiceUnavailable {
		t.Errorf("request after rejected handover returned %d, want 503", status)
	}
}

func TestEveryProviderNeedsAnOrganisation(t *testing.T) {
	for _, entry := range []credentialbroker.Provider{
		{ID: "cloud", Kind: "github", Host: "github.com"},
		{ID: "enterprise", Kind: "github-enterprise", Host: "git.example"},
		{ID: "azure", Kind: "azure-devops", Host: "dev.azure.com"},
	} {
		if _, err := credentialbroker.NewProviders([]credentialbroker.Provider{entry}); err == nil {
			t.Errorf("%s allowed an empty organisation", entry.Kind)
		}
	}
}

type brokerFixture struct {
	close      func()
	gitURL     string
	client     *http.Client
	socket     *http.Client
	management *credentialbroker.ManagementClient
}

func seedAudit(t *testing.T, event string, size int) (string, int) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	line := fmt.Sprintf("{\"version\":1,\"event\":%q}\n", event)
	history := strings.Repeat(line, size/len(line))
	if err := os.WriteFile(path, []byte(history), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, len(history)
}

func startBroker(t *testing.T, provider credentialbroker.Provider, certificateHost string, upstream http.Handler, auditPath string) brokerFixture {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the gateway container uses Unix sockets on Linux")
	}
	dir, err := os.MkdirTemp("", "pj-broker-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	providers, err := credentialbroker.NewProviders([]credentialbroker.Provider{provider})
	if err != nil {
		t.Fatal(err)
	}

	cert, roots := testCertificate(t, certificateHost)
	server := httptest.NewUnstartedServer(upstream)
	server.Config.ErrorLog = nil
	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	server.StartTLS()
	t.Cleanup(server.Close)

	loopback := []netip.Addr{netip.MustParseAddr("127.0.0.1")}
	const outside = "192.0.2.17"
	var dialer net.Dialer
	g, err := gateway.Start(gateway.Config{
		Addresses: loopback, GitHosts: providers.Hosts(),
		Resolve: func(_ context.Context, name string) ([]netip.Addr, error) {
			if name != provider.Host+"." {
				return nil, fmt.Errorf("unexpected provider name")
			}
			return []netip.Addr{netip.MustParseAddr(outside)}, nil
		},
		Connect: func(ctx context.Context, address netip.AddrPort) (net.Conn, error) {
			if address.String() != outside+":443" {
				return nil, fmt.Errorf("unexpected upstream address")
			}
			return dialer.DialContext(ctx, "tcp", server.Listener.Addr().String())
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Close)

	if auditPath == "" {
		auditPath = filepath.Join(dir, "audit.jsonl")
	}
	audit, err := credentialbroker.OpenAudit(auditPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { audit.Close() })

	socketPath := filepath.Join(dir, "management.sock")
	b, err := credentialbroker.Start(credentialbroker.Config{
		Addresses: loopback, Providers: providers, Socket: socketPath,
		Audit: audit, Reach: g.ReachGitHost, RootCAs: roots,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)

	management := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socketPath)
		},
		DisableKeepAlives: true,
	}
	return brokerFixture{
		close:  b.Close,
		gitURL: "http://" + b.Endpoints()[0].String(),
		client: &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		socket:     &http.Client{Timeout: 5 * time.Second, Transport: management},
		management: credentialbroker.NewManagementClient(socketPath),
	}
}

func (b brokerFixture) manage(t *testing.T, method, id, input string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, "http://gateway/providers/"+id, strings.NewReader(input))
	if err != nil {
		t.Fatal("could not create the management request")
	}
	resp, err := b.socket.Do(req)
	if err != nil {
		t.Fatal("could not reach the management socket")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("management returned HTTP %d for %s", resp.StatusCode, method)
	}
}

func (b brokerFixture) request(t *testing.T, method, target string, input io.Reader) (string, int) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, target, input)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := b.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Header.Get("Location") != "" || resp.Header.Get("Set-Cookie") != "" {
		t.Fatal("the credential broker forwarded provider response headers outside the Git protocol")
	}
	return string(body), resp.StatusCode
}

func testCertificate(t *testing.T, host string) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, roots
}

func fakePAT() string {
	var secret [24]byte
	rand.Read(secret[:])
	return hex.EncodeToString(secret[:])
}

func gitRun(t *testing.T, git, dir string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, git, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "NO_PROXY=*")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
}

func TestBrokerRecordsProviderResultsWithoutErrorDetails(t *testing.T) {
	provider := credentialbroker.Provider{ID: "cloud", Kind: "github", Host: "github.com", Organisation: "team"}
	for _, tc := range []struct {
		host, result string
		code         int
	}{
		{provider.Host, "access-rejected", http.StatusUnauthorized},
		{"wrong.example", "certificate-rejected", http.StatusOK},
		{provider.Host, "git-response", http.StatusOK},
	} {
		t.Run(tc.result, func(t *testing.T) {
			token := fakePAT()
			path := filepath.Join(t.TempDir(), "events.jsonl")
			b := startBroker(t, provider, tc.host, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.code != http.StatusOK {
					http.Error(w, token, tc.code)
					return
				}
				w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
			}), path)
			b.manage(t, http.MethodPut, provider.ID, token)
			b.request(t, http.MethodGet, b.gitURL+"/git/github.com/team/project.git/info/refs?service=git-upload-pack", nil)
			b.close() // Drain queued results before reading the file.
			data, err := os.ReadFile(path)
			if err != nil || strings.Contains(string(data), token) {
				t.Fatal("could not read a token-free audit file")
			}
			var use, outcome struct{ Event, RequestID, Result string }
			d := json.NewDecoder(strings.NewReader(string(data)))
			if d.Decode(&use) != nil || d.Decode(&outcome) != nil || use.Event != "git-credential-use" ||
				outcome.Event != "git-credential-result" || outcome.Result != tc.result ||
				use.RequestID == "" || use.RequestID != outcome.RequestID {
				t.Fatal("missing or mismatched credential-use and result records")
			}
		})
	}
}
