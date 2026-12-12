package e2e

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const testAccessToken = "fake-sandbox-token-with-32-bytes-minimum"

type gatewayAccessFile struct {
	Listen            string            `json:"listen"`
	AgentContainer    string            `json:"agent_container"`
	Token             string            `json:"token"`
	Routes            map[string]uint16 `json:"routes"`
	UserFacingSSHPort uint16            `json:"user_facing_ssh_port,omitempty"`
	UserFacingSSH     bool              `json:"user_facing_ssh,omitempty"`
}

// waitDiagnostic synchronizes with startup and with each SIGHUP, which
// the gateway handles asynchronously.
func (g *runningGateway) waitDiagnostic(t *testing.T, message string, count int) {
	t.Helper()
	deadline := time.Now().Add(patience)
	for {
		stderr := g.diagnostics(t)
		if strings.Count(stderr, message) >= count {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("waiting for %q %d times, got stderr %q", message, count, stderr)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestGatewayNoneKeepsToolAndUserFacingSSHAccessClosed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("access configuration reload uses SIGHUP")
	}
	path := filepath.Join(t.TempDir(), "access.json")
	cfg := gatewayAccessFile{
		Listen: "127.0.0.2:17980", AgentContainer: "127.0.0.3", Token: testAccessToken,
		Routes:            map[string]uint16{"editor.sandbox.localhost": 8080},
		UserFacingSSHPort: 2222, UserFacingSSH: true,
	}
	writeGatewayAccess(t, path, cfg)
	g := startGatewayWithAccess(t, nil, false, "--network-mode", "none", "--access-config", path, "--tailscale")
	for attempt := 1; attempt <= 2; attempt++ {
		if attempt == 2 {
			reloadGatewayAccess(t, g, path, cfg)
		}
		g.waitDiagnostic(t, "network mode none keeps inbound access closed. Restart with --network-mode allowlist or --network-mode full", attempt)
		// The shared port must still be free, even with both grants present.
		listener, err := net.Listen("tcp4", cfg.Listen)
		if err != nil {
			t.Fatalf("inbound port unavailable in none mode: %v", err)
		}
		listener.Close()
	}
}

func TestGatewayReservesEgressPortsAndAddressesForEveryAccessStart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("access configuration reload uses SIGHUP")
	}
	path := filepath.Join(t.TempDir(), "access.json")
	cfg := gatewayAccessFile{Listen: "127.0.0.2:15432", AgentContainer: "127.0.0.3", Token: testAccessToken}
	writeGatewayAccess(t, path, cfg)
	g := startGatewayWithAccess(t, nil, false, "--access-config", path,
		"--forward", "15432=db.example:5432", "--workstation-service", "model=192.0.2.7:11434")
	const reserved = "listen port is reserved for egress"
	g.waitDiagnostic(t, reserved, 1)
	for i, service := range []string{"workstation service", "DNS", "HTTP", "TLS"} {
		port := netip.MustParseAddrPort(g.endpoints[service]).Port()
		cfg.Listen = fmt.Sprintf("127.0.0.2:%d", port)
		reloadGatewayAccess(t, g, path, cfg)
		g.waitDiagnostic(t, reserved, i+2)
	}
	for i, pair := range [][2]string{
		{"127.0.0.1:0", "127.0.0.3"},
		{"127.0.0.2:0", "::ffff:127.0.0.1"},
		{"192.0.2.7:0", "127.0.0.3"},
		{"127.0.0.2:0", "64:ff9b::c000:207"},
	} {
		cfg.Listen, cfg.AgentContainer = pair[0], pair[1]
		reloadGatewayAccess(t, g, path, cfg)
		g.waitDiagnostic(t, "cannot use a gateway egress address or a workstation service address", i+1)
	}
}

func TestGatewayFullAuditsOnlyEgressWithToolAccess(t *testing.T) {
	requireLoopbackNetwork(t)
	dir := t.TempDir()
	path, events := filepath.Join(dir, "access.json"), filepath.Join(dir, "events.jsonl")
	agent := serveAgentContainerHTTP(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "editor")
	}))
	writeGatewayAccess(t, path, gatewayAccessFile{
		Listen: "127.0.0.2:0", AgentContainer: agent.Addr().String(), Token: testAccessToken,
		Routes: map[string]uint16{"editor.sandbox.localhost": agent.Port()},
	})
	g := startGatewayWithAccess(t, nil, true, "--network-mode", "full", "--access-config", path,
		"--audit-events", events, "--workstation-service", "model=192.0.2.7:11434")
	client := &http.Client{Timeout: patience}
	defer client.CloseIdleConnections()
	for _, name := range []string{"model.workstation.internal", "host.docker.internal", "editor.sandbox.localhost"} {
		want := http.StatusBadRequest
		if name == "editor.sandbox.localhost" {
			want = http.StatusOK
		}
		if status, _ := requestGatewayAccess(t, client, g, name, testAccessToken); status != want {
			t.Errorf("inbound request to %s got %d, want %d", name, status, want)
		}
	}
	// The workstation service attempt is audited before the unreachable dial.
	if _, err := io.Copy(io.Discard, g.connect(t, "workstation service")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(events)
	if err != nil {
		t.Fatal(err)
	}
	var event struct{ Event, Host string }
	if err := json.Unmarshal(data, &event); err != nil || event.Event != "egress" || event.Host != "model.workstation.internal" {
		t.Fatalf("want exactly one egress event for the workstation service, got %q", data)
	}
}

func TestGatewayAccessRequiresTokenOnEveryRequest(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the gateway access file uses Unix permission bits")
	}
	var requests atomic.Int32
	agentContainer := serveAgentContainerHTTP(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "" {
			t.Error("the access token reached the agent container")
		}
		if r.Host != "editor.sandbox.localhost:7000" || r.URL.RequestURI() != "/workspace?theme=dark" {
			t.Errorf("agent container received Host %q, URI %q", r.Host, r.URL.RequestURI())
		}
		io.WriteString(w, "editor")
	}))
	path := filepath.Join(t.TempDir(), "access.json")
	writeGatewayAccess(t, path, gatewayAccessFile{
		Listen: "127.0.0.2:0", AgentContainer: agentContainer.Addr().String(), Token: testAccessToken,
		Routes: map[string]uint16{"editor.sandbox.localhost": agentContainer.Port()},
	})
	g := startGatewayWithAccess(t, nil, true, "--access-config", path)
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
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+g.endpoints["access"]+"/workspace?theme=dark", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Host = "editor.sandbox.localhost:7000"
	request.SetBasicAuth("prompt-jail", testAccessToken)
	request.Header.Set("Sec-Fetch-Site", "cross-site")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Errorf("cross-site browser request status = %d, want 403", response.StatusCode)
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("agent container received %d requests, want 1", got)
	}
}

func TestGatewayEgressRunsWithoutTheAccessFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("access configuration reload uses SIGHUP")
	}
	path := filepath.Join(t.TempDir(), "access.json")
	g := startGatewayWithAccess(t, []string{"allowed.example"}, false, "--access-config", path)
	g.waitDiagnostic(t, "Egress is running. Resolve the error and send SIGHUP to retry inbound access.", 1)
	addresses, err := g.resolver().LookupNetIP(t.Context(), "ip4", "allowed.example.")
	if err != nil || len(addresses) != 1 || addresses[0] != netip.MustParseAddr("127.0.0.1") {
		t.Fatalf("DNS answer with a missing access file = %v, %v", addresses, err)
	}
	upstream := serveAgentContainerHTTP(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "editor")
	}))
	reloadGatewayAccess(t, g, path, gatewayAccessFile{
		Listen: "127.0.0.2:0", AgentContainer: upstream.Addr().String(), Token: testAccessToken,
		Routes: map[string]uint16{"editor.sandbox.localhost": upstream.Port()},
	})
	announced := make(chan string, 1)
	go func() {
		line, _ := g.rest.ReadString('\n')
		announced <- line
	}()
	select {
	case line := <-announced:
		var address string
		if _, err := fmt.Sscanf(line, "Listening for access on %s", &address); err != nil {
			t.Fatalf("workstation listener announcement = %q: %v", line, err)
		}
		g.endpoints["access"] = address
	case <-time.After(patience):
		t.Fatal("the gateway did not open inbound access after reload")
	}
	client := &http.Client{Timeout: patience}
	defer client.CloseIdleConnections()
	if status, body := requestGatewayAccess(t, client, g, "editor.sandbox.localhost", testAccessToken); status != http.StatusOK || body != "editor" {
		t.Errorf("new access route = (%d, %q), want (200, editor)", status, body)
	}
}

func TestGatewayAccessRoutesChangeWhileRunning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("access configuration reload uses SIGHUP")
	}
	first := serveAgentContainerHTTP(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "first service")
	}))
	second := serveAgentContainerHTTP(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "second service")
	}))
	path := filepath.Join(t.TempDir(), "access.json")
	config := gatewayAccessFile{
		Listen: "127.0.0.2:0", AgentContainer: first.Addr().String(), Token: testAccessToken,
		Routes: map[string]uint16{"first.sandbox.localhost": first.Port()},
	}
	writeGatewayAccess(t, path, config)
	g := startGatewayWithAccess(t, nil, true, "--access-config", path)
	client := &http.Client{Timeout: patience}
	defer client.CloseIdleConnections()
	if status, body := requestGatewayAccess(t, client, g, "first.sandbox.localhost", testAccessToken); status != http.StatusOK || body != "first service" {
		t.Fatalf("initial route = (%d, %q), want (200, first service)", status, body)
	}
	if err := os.WriteFile(path, []byte(`{"routes":{"first.sandbox.localhost":70000}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := g.process.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(patience)
	for {
		stderr := g.diagnostics(t)
		if strings.Contains(stderr, "cannot reload inbound access: invalid JSON value at byte ") &&
			strings.Contains(stderr, "The routes field needs port numbers from 1 to 65535. The previous access policy remains in effect.\n") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the gateway did not report the rejected access reload; stderr: %s", stderr)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if status, body := requestGatewayAccess(t, client, g, "first.sandbox.localhost", testAccessToken); status != http.StatusOK || body != "first service" {
		t.Fatalf("previous route after rejected reload = (%d, %q), want (200, first service)", status, body)
	}
	config.Routes = map[string]uint16{"First.Sandbox.Localhost.": second.Port()}
	reloadGatewayAccess(t, g, path, config)
	g.waitDiagnostic(t, "Use a new host name for the new destination. The previous access policy remains in effect.", 1)
	if status, body := requestGatewayAccess(t, client, g, "first.sandbox.localhost", testAccessToken); status != http.StatusOK || body != "first service" {
		t.Fatalf("route after rejected port change = (%d, %q), want (200, first service)", status, body)
	}
	config.Routes = map[string]uint16{"Second.Sandbox.Localhost": second.Port()}
	reloadGatewayAccess(t, g, path, config)
	deadline = time.Now().Add(patience)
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
	if status, body := requestGatewayAccess(t, client, g, "first.sandbox.localhost", testAccessToken); status != http.StatusNotFound ||
		!strings.Contains(body, "No tool route is configured for first.sandbox.localhost. Check the routes field") {
		t.Errorf("removed route response = (%d, %q), want a 404 with the host name and the configuration field", status, body)
	}
}

func TestGatewayRelaysUserFacingSSHOnTheAccessPortOnlyWhileEnabled(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("access configuration reload uses SIGHUP")
	}
	upstreamListener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 3)})
	if err != nil {
		t.Fatal(err)
	}
	defer upstreamListener.Close()
	path := filepath.Join(t.TempDir(), "access.json")
	config := gatewayAccessFile{
		Listen: "127.0.0.2:0", AgentContainer: "127.0.0.3", Token: testAccessToken,
		UserFacingSSHPort: upstreamListener.Addr().(*net.TCPAddr).AddrPort().Port(),
	}
	writeGatewayAccess(t, path, config)
	events := filepath.Join(t.TempDir(), "egress.jsonl")
	g := startGatewayWithAccess(t, nil, true, "--access-config", path, "--network-mode", "full", "--audit-events", events)
	const authority = "prompt-jail-ssh:22"
	request := "CONNECT " + authority + " HTTP/1.1\r\nHost: " + authority + "\r\n"
	connect := func(token, payload string) (int, net.Conn) {
		t.Helper()
		conn := g.connect(t, "access")
		head := request
		if token != "" {
			head += "Proxy-Authorization: " + basicAccess(token) + "\r\n"
		}
		status, buffered := readAccessResponse(t, conn, head+"\r\n"+payload, http.MethodConnect)
		return status, buffered
	}
	if status, conn := connect(testAccessToken, ""); status != http.StatusNotFound {
		conn.Close()
		t.Fatalf("disabled user-facing SSH returned %d, want 404", status)
	} else {
		body, err := io.ReadAll(conn)
		conn.Close()
		if err != nil || !strings.Contains(string(body), "User-facing SSH is off for this sandbox.") {
			t.Errorf("disabled user-facing SSH response = %q, %v; want an explanation that user-facing SSH is off", body, err)
		}
	}
	config.UserFacingSSH = true
	reloadGatewayAccess(t, g, path, config)
	var client net.Conn
	deadline := time.Now().Add(patience)
	for {
		status, conn := connect(testAccessToken, "SSH-2.0-test-client\r\n")
		if status == http.StatusOK {
			client = conn
			break
		}
		conn.Close()
		if time.Now().After(deadline) {
			t.Fatalf("user-facing SSH did not open, last status %d", status)
		}
		time.Sleep(10 * time.Millisecond)
	}
	defer client.Close()
	if status, conn := connect("", ""); status != http.StatusProxyAuthRequired {
		conn.Close()
		t.Fatalf("tokenless user-facing SSH returned %d, want 407", status)
	} else {
		conn.Close()
	}
	if err := upstreamListener.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	upstream, err := upstreamListener.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	defer upstream.Close()
	if err := upstream.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	assertReceived(t, upstream, "SSH-2.0-test-client\r\n")
	if _, err := io.WriteString(upstream, "SSH-2.0-test-server\r\n"); err != nil {
		t.Fatal(err)
	}
	assertReceived(t, client, "SSH-2.0-test-server\r\n")
	config.UserFacingSSH = false
	reloadGatewayAccess(t, g, path, config)
	for _, conn := range []net.Conn{client, upstream} {
		if _, err := conn.Read(make([]byte, 1)); err != io.EOF {
			t.Errorf("established user-facing SSH did not close: %v", err)
		}
	}
	if status, conn := connect(testAccessToken, ""); status != http.StatusNotFound {
		conn.Close()
		t.Fatalf("user-facing SSH returned %d after disabling, want 404", status)
	} else {
		conn.Close()
	}
	if data, err := os.ReadFile(events); err != nil || len(data) != 0 {
		t.Errorf("expected no egress events for user-facing SSH, got %q, %v", data, err)
	}
}

func TestGatewayRevokesAnUpgradedToolConnection(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("access configuration reload uses SIGHUP")
	}
	upstreamClosed := make(chan struct{}, 2)
	upstream := serveAgentContainerHTTP(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, stream, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		if _, err := stream.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n"); err != nil {
			t.Error(err)
			return
		}
		if err := stream.Flush(); err != nil {
			t.Error(err)
			return
		}
		io.Copy(conn, stream)
		upstreamClosed <- struct{}{}
	}))
	path := filepath.Join(t.TempDir(), "access.json")
	config := gatewayAccessFile{
		Listen: "127.0.0.2:0", AgentContainer: upstream.Addr().String(), Token: testAccessToken,
		Routes: map[string]uint16{"editor.sandbox.localhost": upstream.Port()},
	}
	writeGatewayAccess(t, path, config)
	g := startGatewayWithAccess(t, nil, true, "--access-config", path)
	connect := func(token string) net.Conn {
		t.Helper()
		request := "GET / HTTP/1.1\r\nHost: editor.sandbox.localhost\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nAuthorization: " +
			basicAccess(token) + "\r\n\r\n"
		status, conn := readAccessResponse(t, g.connect(t, "access"), request, http.MethodGet)
		if status != http.StatusSwitchingProtocols {
			t.Fatalf("upgraded route status %d, want 101", status)
		}
		return conn
	}
	client := connect(testAccessToken)
	if _, err := io.WriteString(client, "editor data"); err != nil {
		t.Fatal(err)
	}
	assertReceived(t, client, "editor data")

	config.Token = "new-sandbox-token-with-32-bytes-minimum"
	reloadGatewayAccess(t, g, path, config)
	if _, err := client.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("upgraded route remained open after token rotation: %v", err)
	}
	select {
	case <-upstreamClosed:
	case <-time.After(patience):
		t.Fatal("the agent container connection remained open after token rotation")
	}
	client = connect(config.Token)
	config.Routes = nil
	reloadGatewayAccess(t, g, path, config)
	if _, err := client.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("upgraded route remained open after route removal: %v", err)
	}
	select {
	case <-upstreamClosed:
	case <-time.After(patience):
		t.Fatal("the agent container connection remained open after route removal")
	}
}

func reloadGatewayAccess(t *testing.T, g *runningGateway, path string, config gatewayAccessFile) {
	t.Helper()
	writeGatewayAccess(t, path, config)
	if err := g.process.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
}

func basicAccess(token string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte("prompt-jail:"+token))
}

type bufferedAccessConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c bufferedAccessConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

func readAccessResponse(t *testing.T, conn net.Conn, request, method string) (int, net.Conn) {
	t.Helper()
	if _, err := fmt.Fprint(conn, request); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, &http.Request{Method: method})
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, bufferedAccessConn{conn, reader}
}

func assertReceived(t *testing.T, to net.Conn, message string) {
	t.Helper()
	data := make([]byte, len(message))
	if _, err := io.ReadFull(to, data); err != nil || string(data) != message {
		t.Fatalf("relayed %q (%v), want %q", data, err, message)
	}
}

func serveAgentContainerHTTP(t *testing.T, handler http.Handler) netip.AddrPort {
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
		request.Header.Add("Authorization", basicAccess(token))
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusUnauthorized && response.Header.Get("WWW-Authenticate") != `Basic realm="prompt-jail"` {
		t.Error("an unauthorized browser request did not receive the Basic authentication challenge")
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(body)
}
