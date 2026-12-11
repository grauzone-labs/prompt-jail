package e2e

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const testAccessToken = "fake-sandbox-token-with-32-bytes-minimum"

type gatewayAccessFile struct {
	Listen        string            `json:"listen"`
	Agent         string            `json:"agent"`
	Token         string            `json:"token"`
	Routes        map[string]uint16 `json:"routes"`
	SSHListenPort uint16            `json:"ssh_listen_port,omitempty"`
	SSHAgentPort  uint16            `json:"ssh_agent_port,omitempty"`
	SSHEnabled    bool              `json:"ssh_enabled,omitempty"`
}

func TestGatewayAccessRequiresTokenOnEveryRequest(t *testing.T) {
	var requests atomic.Int32
	agent := serveAgentHTTP(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Prompt-Jail-Access") != "" {
			t.Error("the access token reached the agent container")
		}
		if r.Host != "editor.sandbox.localhost:7000" || r.URL.RequestURI() != "/workspace?theme=dark" {
			t.Errorf("agent received Host %q, URI %q", r.Host, r.URL.RequestURI())
		}
		io.WriteString(w, "editor")
	}))
	path := filepath.Join(t.TempDir(), "access.json")
	writeGatewayAccess(t, path, gatewayAccessFile{
		Listen: "127.0.0.2:0", Agent: agent.Addr().String(), Token: testAccessToken,
		Routes: map[string]uint16{"editor.sandbox.localhost": agent.Port()},
	})
	g := startGatewayWithOptions(t, nil, 4, "--access-config", path)
	client := &http.Client{Timeout: patience}
	defer client.CloseIdleConnections()
	for _, tc := range []struct {
		token []string
		code  int
	}{
		{nil, http.StatusUnauthorized},
		{[]string{"some-other-sandbox-token"}, http.StatusUnauthorized},
		{[]string{testAccessToken, testAccessToken}, http.StatusUnauthorized},
		{[]string{testAccessToken}, http.StatusOK},
		{nil, http.StatusUnauthorized},
	} {
		status, body := requestGatewayAccess(t, client, g, "editor.sandbox.localhost:7000", tc.token...)
		if status != tc.code || (status == http.StatusOK && body != "editor") {
			t.Errorf("gateway status %d, body %q, want status %d", status, body, tc.code)
		}
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("agent received %d requests, want 1", got)
	}
}

func TestGatewayAccessRoutesChangeWhileRunning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("access config reload uses SIGHUP")
	}
	first := serveAgentHTTP(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "first service")
	}))
	second := serveAgentHTTP(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "second service")
	}))
	path := filepath.Join(t.TempDir(), "access.json")
	config := gatewayAccessFile{
		Listen: "127.0.0.2:0", Agent: first.Addr().String(), Token: testAccessToken,
		Routes: map[string]uint16{"first.sandbox.localhost": first.Port()},
	}
	writeGatewayAccess(t, path, config)
	g := startGatewayWithOptions(t, nil, 4, "--access-config", path)
	client := &http.Client{Timeout: patience}
	defer client.CloseIdleConnections()
	if status, body := requestGatewayAccess(t, client, g, "first.sandbox.localhost", testAccessToken); status != http.StatusOK || body != "first service" {
		t.Fatalf("initial route = (%d, %q), want (200, first service)", status, body)
	}
	config.Routes = map[string]uint16{"Second.Sandbox.Localhost": second.Port()}
	writeGatewayAccess(t, path, config)
	if err := g.process.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(patience)
	for {
		status, body := requestGatewayAccess(t, client, g, "second.sandbox.localhost.:7000", testAccessToken)
		if status == http.StatusOK && body == "second service" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("added route = (%d, %q), want (200, second service)", status, body)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if status, _ := requestGatewayAccess(t, client, g, "first.sandbox.localhost", testAccessToken); status != http.StatusNotFound {
		t.Errorf("removed route status = %d, want 404", status)
	}
}

func TestGatewayRelaysSSHOnlyWhileEnabled(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("access config reload uses SIGHUP")
	}
	agent, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 3)})
	if err != nil {
		t.Fatal(err)
	}
	defer agent.Close()
	reserved, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 2)})
	if err != nil {
		t.Fatal(err)
	}
	sshAddress := reserved.Addr().(*net.TCPAddr).AddrPort()
	defer reserved.Close()
	path := filepath.Join(t.TempDir(), "access.json")
	config := gatewayAccessFile{
		Listen: "127.0.0.2:0", Agent: "127.0.0.3", Token: testAccessToken,
		SSHListenPort: sshAddress.Port(), SSHAgentPort: agent.Addr().(*net.TCPAddr).AddrPort().Port(),
	}
	writeGatewayAccess(t, path, config)
	g := startGatewayWithOptions(t, nil, 4, "--access-config", path)
	reserved.Close()
	assertSSHPortClosed(t, sshAddress)

	config.SSHEnabled = true
	writeGatewayAccess(t, path, config)
	if err := g.process.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	var client net.Conn
	deadline := time.Now().Add(patience)
	for {
		client, err = net.DialTimeout("tcp", sshAddress.String(), time.Second)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("SSH relay did not open: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	defer client.Close()
	if err := agent.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	upstream, err := agent.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	defer upstream.Close()
	for _, conn := range []net.Conn{client, upstream} {
		if err := conn.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
	}
	assertRelayed(t, upstream, client, "SSH-2.0-test-server\r\n")
	assertRelayed(t, client, upstream, "SSH-2.0-test-client\r\n")

	config.SSHEnabled = false
	writeGatewayAccess(t, path, config)
	if err := g.process.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	for _, conn := range []net.Conn{client, upstream} {
		if _, err := conn.Read(make([]byte, 1)); err != io.EOF {
			t.Errorf("the relay left an established connection open after disabling SSH: %v", err)
		}
	}
	assertSSHPortClosed(t, sshAddress)
}

func assertSSHPortClosed(t *testing.T, address netip.AddrPort) {
	t.Helper()
	if conn, err := net.DialTimeout("tcp", address.String(), time.Second); err == nil {
		conn.Close()
		t.Fatal("the SSH relay accepted a connection while disabled")
	}
}

func assertRelayed(t *testing.T, from, to net.Conn, message string) {
	t.Helper()
	if _, err := io.WriteString(from, message); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, len(message))
	if _, err := io.ReadFull(to, data); err != nil || string(data) != message {
		t.Fatalf("relayed %q (%v), want %q", data, err, message)
	}
}

func serveAgentHTTP(t *testing.T, handler http.Handler) netip.AddrPort {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.3:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: handler}}
	server.Start()
	t.Cleanup(server.Close)
	return listener.Addr().(*net.TCPAddr).AddrPort()
}

func writeGatewayAccess(t *testing.T, path string, config gatewayAccessFile) {
	t.Helper()
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".new", data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
}

func requestGatewayAccess(t *testing.T, client *http.Client, g *runningGateway, host string, tokens ...string) (int, string) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+g.endpoints["access"]+"/workspace?theme=dark", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Host = host
	for _, token := range tokens {
		request.Header.Add("Prompt-Jail-Access", token)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(body)
}
