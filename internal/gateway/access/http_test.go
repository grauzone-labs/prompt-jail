package access

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/netip"
	"net/textproto"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const testToken = "unused-test-token-at-least-32-characters"

const requestHostName = "editor.sandbox.localhost"

func testConfig() Config {
	return Config{
		EndpointConfig: EndpointConfig{
			Listen:         netip.MustParseAddrPort("127.0.0.2:0"),
			AgentContainer: netip.MustParseAddr("127.0.0.3"),
		},
		Policy: Policy{Token: testToken},
	}
}

type testReservations struct {
	disabled bool
	address  netip.Addr
	port     uint16
}

func (r testReservations) PermitsInbound() bool                 { return !r.disabled }
func (r testReservations) ReservesAddress(addr netip.Addr) bool { return addr == r.address }
func (r testReservations) ReservesPort(port uint16) bool        { return port != 0 && port == r.port }

func TestAccessChecksReservationsBeforeServing(t *testing.T) {
	config := testConfig()
	config.Listen = netip.MustParseAddrPort("127.0.0.2:7000")
	for _, tc := range []struct {
		reserved Reservations
		want     string
	}{
		{nil, "inbound access requires gateway reservations in allowlist or full mode"},
		{testReservations{disabled: true}, "inbound access requires gateway reservations in allowlist or full mode"},
		{testReservations{address: config.Listen.Addr()}, "listen cannot use"},
		{testReservations{address: config.AgentContainer}, "agent_container cannot use"},
		{testReservations{port: config.Listen.Port()}, "listen port is reserved"},
	} {
		server, err := Start(config, tc.reserved, new(RouteHistory))
		if server != nil {
			server.Close()
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Start with %+v returned %v, want %q", tc.reserved, err, tc.want)
		}
	}
}

func listenAccess(t *testing.T, config Config) *Server {
	t.Helper()
	server, err := Start(config, testReservations{}, new(RouteHistory))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Close)
	return server
}

func TestAccessTokenLengthBoundaries(t *testing.T) {
	for _, tc := range []struct {
		length int
		accept bool
	}{{0, false}, {31, false}, {32, true}, {256, true}, {257, false}} {
		t.Run(fmt.Sprint(tc.length), func(t *testing.T) {
			config := testConfig()
			config.Token = strings.Repeat("a", tc.length)
			server, err := Start(config, testReservations{}, new(RouteHistory))
			if server != nil {
				t.Cleanup(server.Close)
			}
			if (err == nil) != tc.accept {
				t.Fatalf("Start accepted a token of %d characters = %v, want %v", tc.length, err == nil, tc.accept)
			}
			if tc.length == 0 && !strings.Contains(err.Error(), "token field is required") {
				t.Errorf("empty token error = %v, want the missing field diagnostic", err)
			}
		})
	}
}

func TestAccessRefusesMalformedRequests(t *testing.T) {
	server := listenAccess(t, testConfig())
	for _, tc := range []struct {
		name    string
		request string
		want    int
	}{
		{"absolute-form target", "GET http://elsewhere.localhost/ HTTP/1.1\r\nHost: elsewhere.localhost", 400},
		{"IPv4 host", "GET / HTTP/1.1\r\nHost: 127.0.0.3:8000", 400},
		{"IPv6 host", "GET / HTTP/1.1\r\nHost: [::1]:8000", 400},
		{"bare localhost host", "GET / HTTP/1.1\r\nHost: localhost:7000", 400},
		{"host outside localhost", "GET / HTTP/1.1\r\nHost: editor.sandbox.example:7000", 400},
		{"other CONNECT authority", "CONNECT elsewhere.localhost:22 HTTP/1.1\r\nHost: elsewhere.localhost:22", 400},
		{"CONNECT with body", "CONNECT prompt-jail-ssh:22 HTTP/1.1\r\nHost: prompt-jail-ssh:22\r\nContent-Length: 1", 400},
		{"chunked CONNECT", "CONNECT prompt-jail-ssh:22 HTTP/1.1\r\nHost: prompt-jail-ssh:22\r\nTransfer-Encoding: chunked", 400},
		{"same-site other origin", "GET / HTTP/1.1\r\nHost: editor.sandbox.localhost\r\nSec-Fetch-Site: same-site", 403},
		{"different origin", "GET / HTTP/1.1\r\nHost: editor.sandbox.localhost\r\nOrigin: http://different.sandbox.localhost", 403},
		{"different origin port", "GET / HTTP/1.1\r\nHost: editor.sandbox.localhost:7000\r\nOrigin: http://editor.sandbox.localhost:7100", 403},
		{"opaque origin", "GET / HTTP/1.1\r\nHost: editor.sandbox.localhost\r\nOrigin: null", 403},
		{"no token", "GET / HTTP/1.1\r\nHost: editor.sandbox.localhost", 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := accessConn(t, server, 5*time.Second)
			if _, err := io.WriteString(conn, tc.request+"\r\n\r\n"); err != nil {
				t.Fatal(err)
			}
			response, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			if response.StatusCode != tc.want {
				t.Errorf("status = %d, want %d", response.StatusCode, tc.want)
			}
			if tc.want == 401 && !response.Close {
				t.Error("the gateway kept an unauthenticated connection open")
			}
			if tc.want != http.StatusUnauthorized && (response.Header.Get("WWW-Authenticate") != "" || response.Header.Get("Proxy-Authenticate") != "") {
				t.Error("the gateway offered a login challenge for a refused request")
			}
		})
	}
}

func TestAccessRefusalClosesConnectionsWithIncompleteBodies(t *testing.T) {
	server := listenAccess(t, testConfig())
	for _, tc := range []struct {
		name    string
		headers string
		status  int
	}{
		{"unauthenticated fixed-length body", "POST / HTTP/1.1\r\nHost: editor.sandbox.localhost\r\nContent-Length: 10", http.StatusUnauthorized},
		{"unauthenticated chunked body", "POST / HTTP/1.1\r\nHost: editor.sandbox.localhost\r\nTransfer-Encoding: chunked", http.StatusUnauthorized},
		{"invalid CONNECT with a body", "CONNECT prompt-jail-ssh:22 HTTP/1.1\r\nHost: prompt-jail-ssh:22\r\nContent-Length: 10", http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			conn := accessConn(t, server, 3*time.Second)
			if _, err := io.WriteString(conn, tc.headers+"\r\n\r\n"); err != nil {
				t.Fatal(err)
			}
			reader := bufio.NewReader(conn)
			response, err := http.ReadResponse(reader, nil)
			if err != nil {
				t.Fatalf("waiting for refusal while withholding the body: %v", err)
			}
			defer response.Body.Close()
			if response.StatusCode != tc.status || !response.Close {
				t.Errorf("refusal status and connection close = %d, %v, want %d and true", response.StatusCode, response.Close, tc.status)
			}
			if _, err := io.Copy(io.Discard, response.Body); err != nil {
				t.Fatal(err)
			}
			if _, err := reader.ReadByte(); err != io.EOF {
				t.Fatalf("reading after refusal = %v, want EOF", err)
			}
		})
	}
}

func TestAccessLimitsRequestAndResponseHeaders(t *testing.T) {
	upstream := serveTestTool(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/large-response" {
			w.Header().Set("X-Rule-Test", strings.Repeat("b", 72<<10))
		} else {
			w.Header().Set("X-Rule-Test", strings.Repeat("b", 60<<10))
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	server := proxyAccessTo(t, upstream)
	for _, tc := range []struct {
		name, path string
		requestPad int
		want       int
	}{
		{"within request and response limits", "/", 60 << 10, 204},
		{"over request limit", "/", 72 << 10, 431},
		{"over response limit", "/large-response", 0, 502},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := newToolRequest(t, server, tc.path)
			if tc.requestPad > 0 {
				req.Header.Set("X-Rule-Test", strings.Repeat("a", tc.requestPad))
			}
			client := &http.Client{Timeout: 5 * time.Second}
			defer client.CloseIdleConnections()
			response, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			if response.StatusCode != tc.want {
				t.Errorf("status = %d, want %d", response.StatusCode, tc.want)
			}
		})
	}
}

func TestAccessClosesAnIncompleteRequestHeader(t *testing.T) {
	t.Parallel()
	server := listenAccess(t, testConfig())
	conn := accessConn(t, server, 18*time.Second)
	start := time.Now()
	if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: "); err != nil {
		t.Fatal(err)
	}
	_, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("gateway did not close the incomplete request: %v", err)
	}
	assertTenSecondTimeout(t, start)
}

func TestAccessTimesOutBeforeReceivingUpstreamHeaders(t *testing.T) {
	t.Parallel()
	upstream := serveTestTool(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	server := proxyAccessTo(t, upstream)
	client := &http.Client{Timeout: 18 * time.Second}
	defer client.CloseIdleConnections()
	start := time.Now()
	response, err := client.Do(newToolRequest(t, server, "/"))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusBadGateway {
		t.Errorf("status = %d, want 502", response.StatusCode)
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "timed out") {
		t.Errorf("timeout response = %q, want a timeout diagnostic", body)
	}
	assertTenSecondTimeout(t, start)
}

func assertTenSecondTimeout(t *testing.T, start time.Time) {
	t.Helper()
	if duration := time.Since(start); duration < 9*time.Second || duration > 16*time.Second {
		t.Errorf("gateway timed out after %v, want about 10 seconds", duration)
	}
}

func proxyAccessTo(t *testing.T, upstream *httptest.Server) *Server {
	t.Helper()
	config := testConfig()
	config.Routes = map[string]uint16{requestHostName: upstream.Listener.Addr().(*net.TCPAddr).AddrPort().Port()}
	return listenAccess(t, config)
}

func accessConn(t *testing.T, server *Server, timeout time.Duration) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", server.Address().String(), timeout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(timeout)); err != nil {
		t.Fatal(err)
	}
	return conn
}

func newToolRequest(t *testing.T, server *Server, path string) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+server.Address().String()+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = requestHostName
	req.SetBasicAuth("prompt-jail", testToken)
	return req
}

func TestAccessBoundsDialTime(t *testing.T) {
	server, err := newServer(testConfig(), new(RouteHistory))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	observedDial := errors.New("stop before connecting")
	server.agentDialer.ControlContext = func(ctx context.Context, _, _ string, _ syscall.RawConn) error {
		deadline, ok := ctx.Deadline()
		if !ok || deadline.Before(start.Add(10*time.Second)) || deadline.After(time.Now().Add(10*time.Second)) {
			t.Errorf("dial deadline = %v, want a deadline 10 seconds after dialing started", deadline)
		}
		return observedDial
	}
	_, err = server.dialHTTP(t.Context(), "tcp", "127.0.0.3:8080")
	if !errors.Is(err, observedDial) {
		t.Fatalf("dial error = %v, want the error from the socket control hook", err)
	}
}

func TestAccessBoundsIdleConnections(t *testing.T) {
	server, err := newServer(testConfig(), new(RouteHistory))
	if err != nil {
		t.Fatal(err)
	}
	// These are the budgets handed to net/http. Verify them without keeping
	// the suite waiting for the one-minute idle deadlines to expire.
	if server.http.IdleTimeout != time.Minute {
		t.Errorf("downstream idle timeout = %v, want 1 minute", server.http.IdleTimeout)
	}
	if server.policy.transport.IdleConnTimeout != time.Minute || server.policy.transport.MaxIdleConns != 32 {
		t.Errorf("upstream idle timeout and pool size = %v and %d, want 1 minute and 32", server.policy.transport.IdleConnTimeout, server.policy.transport.MaxIdleConns)
	}
}

func TestToolRoutesCannotUseTheUserFacingSSHPort(t *testing.T) {
	config := testConfig()
	config.UserFacingSSHPort = 2222
	server := listenAccess(t, config)
	config.Routes = map[string]uint16{"editor.localhost": 2222}
	for _, enabled := range []bool{false, true} {
		config.UserFacingSSH = enabled
		if err := server.Update(config); err == nil || !strings.Contains(err.Error(), "different port from user_facing_ssh_port") {
			t.Errorf("route to user-facing SSH port with relay enabled=%t: got %v", enabled, err)
		}
	}
}

func TestAccessReloadNamesChangedEndpointFields(t *testing.T) {
	config := testConfig()
	config.UserFacingSSHPort = 2222
	server, err := newServer(config, new(RouteHistory))
	if err != nil {
		t.Fatal(err)
	}
	check := func(next Config, fields string) {
		t.Helper()
		want := "cannot change " + fields + " while the workstation listener is open. Restart the gateway to apply the change"
		if err := server.Update(next); err == nil || err.Error() != want {
			t.Errorf("reload error = %v, want %q", err, want)
		}
	}
	next := testConfig() // The replacement file omits the original port.
	next.UserFacingSSH = true
	check(next, "user_facing_ssh_port")
	next.Listen = netip.MustParseAddrPort("127.0.0.4:7000")
	next.AgentContainer = netip.MustParseAddr("127.0.0.5")
	check(next, "listen, agent_container, user_facing_ssh_port")
	if err := server.Update(config); err != nil {
		t.Fatalf("unchanged endpoints: %v", err)
	}
}

func TestAccessRejectsMissingRouteHistory(t *testing.T) {
	server, err := Start(testConfig(), testReservations{}, nil)
	if server != nil {
		server.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "route history") {
		t.Fatalf("missing route history error = %v", err)
	}
}

func TestAccessStoppedListenerCannotClaimToolNames(t *testing.T) {
	var history RouteHistory
	cfg := testConfig()
	server, err := Start(cfg, testReservations{}, &history)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Close)
	cfg.Listen = server.Address()
	// Simulate a listener failure before the command handles Done.
	if err := server.listener.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-server.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("listener did not stop")
	}

	next := testConfig()
	next.Routes = map[string]uint16{requestHostName: 8080}
	if err := server.Update(next); !errors.Is(err, net.ErrClosed) {
		t.Errorf("update after listener failure = %v, want net.ErrClosed", err)
	}
	server.Close()
	cfg.Routes = map[string]uint16{requestHostName: 9090}
	recovered, err := Start(cfg, testReservations{}, &history)
	if err != nil {
		t.Fatalf("recovery rejected a name that was never served: %v", err)
	}
	recovered.Close()
}

func TestAccessKeepsToolNamesAcrossListenerRestarts(t *testing.T) {
	var history RouteHistory
	cfg := testConfig()
	cfg.Routes = map[string]uint16{requestHostName: 8080}
	server, err := Start(cfg, testReservations{}, &history)
	if err != nil {
		t.Fatal(err)
	}
	// Retry on the same port. A rejected binding must release the socket
	// so a corrected configuration can immediately reopen the listener.
	cfg.Listen = server.Address()
	server.Close()
	cfg.AgentContainer = netip.MustParseAddr("127.0.0.4")
	server, err = Start(cfg, testReservations{}, &history)
	if server != nil {
		server.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "agent container address or port") || !strings.Contains(err.Error(), "new host name") {
		t.Fatalf("reopened on a different agent container address: %v", err)
	}
	cfg.Routes = map[string]uint16{"fresh.localhost": 8080}
	server, err = Start(cfg, testReservations{}, &history)
	if err != nil {
		t.Fatal(err)
	}
	server.Close()
}

func TestAccessBoundsToolNameHistoryWithoutEviction(t *testing.T) {
	config := testConfig()
	server := listenAccess(t, config)
	for batch := range 4 {
		config.Routes = make(map[string]uint16)
		for i := range 1024 {
			config.Routes[fmt.Sprintf("tool%d.localhost", batch*1024+i)] = 8080
		}
		if err := server.Update(config); err != nil {
			t.Fatal(err)
		}
	}
	config.Routes = map[string]uint16{"new.localhost": 8080}
	if err := server.Update(config); err == nil || !strings.Contains(err.Error(), "4096") {
		t.Fatalf("extra name error = %v, want the history limit", err)
	}
	config.Routes = map[string]uint16{"tool0.localhost": 9090}
	if err := server.Update(config); err == nil || !strings.Contains(err.Error(), "new host name") {
		t.Fatalf("first name lost its binding: %v", err)
	}
	config.Routes["tool0.localhost"] = 8080
	if err := server.Update(config); err != nil {
		t.Fatal(err)
	}
}

func TestAccessReportsFirstConflictingToolNameConsistently(t *testing.T) {
	config := testConfig()
	config.Routes = map[string]uint16{
		"alpha.localhost": 8000, "beta.localhost": 8001, "zulu.localhost": 8002,
	}
	server := listenAccess(t, config)
	config.Routes = map[string]uint16{
		"alpha.localhost": 8000, "beta.localhost.": 9001, "ZULU.localhost": 9002,
	}
	// The first name is unchanged. Of the two conflicts, beta sorts
	// first after normalization, regardless of Go's map iteration order.
	for attempt := range 32 {
		err := server.Update(config)
		if err == nil || !strings.Contains(err.Error(), `access route "beta.localhost"`) {
			t.Fatalf("attempt %d: got %v, want the conflict for beta.localhost", attempt+1, err)
		}
	}
}

func TestAccessRetargetDiagnosticNamesTheHostButHidesTheToken(t *testing.T) {
	config := testConfig()
	config.Token = "MixedCaseSecretForTheToolWithAtLeast32Chars"
	name := config.Token + ".sandbox.localhost"
	config.Routes = map[string]uint16{name: 8080, "other.localhost": 8081}
	server := listenAccess(t, config)
	config.Routes[name] = 9000
	err := server.Update(config)
	if err == nil || !strings.Contains(err.Error(), `"<possible access token>.sandbox.localhost"`) ||
		strings.Contains(strings.ToLower(err.Error()), strings.ToLower(config.Token)) {
		t.Error("retarget error should identify the rejected host and redact the token")
	}
}

func TestAccessDiagnosticMasksLongLabelsWithoutIdentifyingThemAsTokens(t *testing.T) {
	for _, tc := range []struct{ host, want string }{
		{"", ""},
		{"editor.localhost", "editor.localhost"},
		{strings.Repeat("a", 31) + ".localhost", strings.Repeat("a", 31) + ".localhost"},
		{strings.Repeat("a", 32) + ".localhost", "<possible access token>.localhost"},
		{"prefix-" + testToken + "-suffix.localhost", "<possible access token>.localhost"},
	} {
		if diagnosticHost(tc.host) != tc.want {
			t.Errorf("unexpected diagnostic for a host name of length %d", len(tc.host))
		}
	}
}

func TestAccessRejectedRotationHidesBothTokens(t *testing.T) {
	config := testConfig()
	const replacement = "ReplacementTokenLongEnoughForAccess"
	name := config.Token + "." + replacement + ".localhost"
	config.Routes = map[string]uint16{name: 8080}
	server := listenAccess(t, config)
	config.Token = replacement
	for _, port := range []uint16{9090, 0} {
		config.Routes[name] = port
		err := server.Update(config)
		if err == nil || !strings.Contains(err.Error(), `"<possible access token>.<possible access token>.localhost"`) ||
			strings.Contains(strings.ToLower(err.Error()), testToken) ||
			strings.Contains(strings.ToLower(err.Error()), strings.ToLower(replacement)) {
			t.Errorf("rejected rotation to port %d should hide both tokens in the route diagnostic", port)
		}
	}
}

func TestAccessReplacementRouteCannotReusePredecessorConnection(t *testing.T) {
	first := serveTestTool(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "first")
	}))
	address := first.Listener.Addr().(*net.TCPAddr)
	server := proxyAccessTo(t, first)
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	check := func(host, want string) {
		t.Helper()
		req := newToolRequest(t, server, "/")
		req.Host = host
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != 200 || string(body) != want {
			t.Fatalf("%s returned %d %q, %v, want 200 from %s", host, resp.StatusCode, body, err, want)
		}
	}
	check(requestHostName, "first")

	// Stop accepting new connections but keep the first tool's accepted
	// connections alive. Only a new dial can reach the replacement.
	if err := first.Listener.Close(); err != nil {
		t.Fatal(err)
	}
	listener, err := net.ListenTCP("tcp4", address)
	if err != nil {
		t.Fatal(err)
	}
	second := &httptest.Server{Listener: listener, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "second")
	})}}
	second.Start()
	t.Cleanup(second.Close)
	const fresh = "replacement.localhost"
	next := testConfig()
	next.Routes = map[string]uint16{fresh: address.AddrPort().Port()}
	if err := server.Update(next); err != nil {
		t.Fatal(err)
	}
	check(fresh, "second")
}

func TestAccessDrainsRetiredPoolAfterLateRequest(t *testing.T) {
	closed := make(chan struct{})
	tool := newTestTool(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "retained")
	}))
	tool.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			close(closed)
		}
	}
	tool.Start()
	t.Cleanup(tool.Close)
	config := testConfig()
	config.Routes = map[string]uint16{requestHostName: tool.Listener.Addr().(*net.TCPAddr).AddrPort().Port()}
	server := listenAccess(t, config)

	// Reload after admission but before the old proxy starts RoundTrip.
	// This request can still open a connection in the retired pool.
	server.mu.Lock()
	target := server.policy.routes[requestHostName]
	proxy := target.serve
	target.serve = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := server.Update(config); err != nil {
			t.Errorf("reload: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		proxy.ServeHTTP(w, r)
	})
	server.policy.routes[requestHostName] = target
	server.mu.Unlock()

	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	resp, err := client.Do(newToolRequest(t, server, "/"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK || string(body) != "retained" {
		t.Fatalf("retained request returned %d %q, %v", resp.StatusCode, body, err)
	}
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("late request left an idle connection in the retired pool")
	}
}

func TestAccessRefusesToRetargetToolNames(t *testing.T) {
	first := serveTestTool(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "first")
	}))
	second := serveTestTool(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "second")
	}))
	firstPort := first.Listener.Addr().(*net.TCPAddr).AddrPort().Port()
	secondPort := second.Listener.Addr().(*net.TCPAddr).AddrPort().Port()
	server := proxyAccessTo(t, first)
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	check := func(host, token string, status int, want string) {
		t.Helper()
		req := newToolRequest(t, server, "/")
		req.Host = host
		req.SetBasicAuth("prompt-jail", token)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != status || !strings.Contains(string(body), want) {
			t.Errorf("%s returned %d %q, %v, want %d containing %q", host, resp.StatusCode, body, err, status, want)
		}
	}
	const fresh = "fresh.sandbox.localhost"
	next := testConfig()
	next.Token = "replacement-token-with-at-least-32-characters"
	next.Routes = map[string]uint16{"EDITOR.Sandbox.Localhost.": secondPort, fresh: firstPort}
	reject := func() {
		t.Helper()
		if err := server.Update(next); err == nil || !strings.Contains(err.Error(), "new host name") ||
			!strings.Contains(err.Error(), `"editor.sandbox.localhost"`) {
			t.Fatalf("retarget error = %v, want a request for a new host name", err)
		}
	}
	reject()
	check(requestHostName, testToken, 200, "first")
	check(fresh, testToken, 404, "")
	check(requestHostName, next.Token, 401, "")

	removed := next
	removed.Routes = nil
	if err := server.Update(removed); err != nil {
		t.Fatal(err)
	}
	reject()
	check(requestHostName, next.Token, 404, "")
	next.Routes = map[string]uint16{requestHostName: firstPort, fresh: secondPort}
	if err := server.Update(next); err != nil {
		t.Fatal(err)
	}
	check(requestHostName, next.Token, 200, "first")
	check(fresh, next.Token, 200, "second")
}

func TestAccessKeepsThePreviousPolicyWhenAnUpdateIsInvalid(t *testing.T) {
	upstream := serveTestTool(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	server := proxyAccessTo(t, upstream)
	rejected := testConfig()
	rejected.Token = "replacement-token-that-would-close-old-access"
	rejected.Routes = map[string]uint16{"-editor.sandbox.localhost": 8080}
	if err := server.Update(rejected); err == nil || !strings.Contains(err.Error(), `access route "-editor.sandbox.localhost" has an invalid host name`) {
		t.Errorf("reload with an invalid route = %v, want the route name in the diagnostic", err)
	}
	rejected.Routes = map[string]uint16{"_" + rejected.Token + ".localhost": 8080}
	if err := server.Update(rejected); err == nil || strings.Contains(err.Error(), rejected.Token) {
		t.Error("an invalid route containing the replacement token should be rejected without logging the token")
	}
	for _, host := range []string{"localhost.", "editor.sandbox.lan", "model.workstation.internal", "host.containers.internal"} {
		rejected.Routes = map[string]uint16{host: 8080}
		want := fmt.Sprintf("access route %q needs a host name under .localhost", host)
		if err := server.Update(rejected); err == nil || err.Error() != want {
			t.Errorf("reload with route %q = %v, want %q", host, err, want)
		}
	}
	rejected.Routes = map[string]uint16{"Editor.sandbox.localhost": 8080, "editor.sandbox.localhost.": 8081}
	wantDuplicate := `access routes "Editor.sandbox.localhost" and "editor.sandbox.localhost." name the same host after ignoring case and a trailing dot`
	if err := server.Update(rejected); err == nil || err.Error() != wantDuplicate {
		t.Errorf("reload with duplicate routes = %v, want %q", err, wantDuplicate)
	}
	rejected.Routes = nil
	rejected.Listen = netip.MustParseAddrPort("127.0.0.4:0")
	if err := server.Update(rejected); err == nil || !strings.Contains(err.Error(), "cannot change listen while the workstation listener is open") {
		t.Errorf("reload with a different listener address = %v, want an explanation of when endpoints are set", err)
	}
	rejected = testConfig()
	rejected.UserFacingSSH = true
	if err := server.Update(rejected); err == nil || !strings.Contains(err.Error(), "user_facing_ssh_port") || !strings.Contains(err.Error(), "restart") {
		t.Errorf("reload without a user-facing SSH port = %v, want the missing field and restart instructions", err)
	}
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	response, err := client.Do(newToolRequest(t, server, "/"))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Errorf("last good route returned %d after invalid update, want 204", response.StatusCode)
	}
}

func TestAccessUsesTheStandardProxyAuthenticationChallenge(t *testing.T) {
	server := listenAccess(t, testConfig())
	conn := accessConn(t, server, 5*time.Second)
	if _, err := io.WriteString(conn, "CONNECT prompt-jail-ssh:22 HTTP/1.1\r\nHost: prompt-jail-ssh:22\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusProxyAuthRequired || response.Header.Get("Proxy-Authenticate") != `Basic realm="prompt-jail"` {
		t.Errorf("CONNECT status and challenge = %d, %q, want 407 and the proxy's Basic realm", response.StatusCode, response.Header.Get("Proxy-Authenticate"))
	}
}

func TestAccessIsolatesGatewayErrorsOnToolOrigins(t *testing.T) {
	upstream := serveTestTool(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(http.ErrAbortHandler)
	}))
	server := proxyAccessTo(t, upstream)
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	for _, status := range []int{401, 403, 404, 502} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			req := newToolRequest(t, server, "/")
			switch status {
			case 401:
				req.Header.Del("Authorization")
			case 403:
				req.Header.Set("Service-Worker", "script")
			case 404:
				req.Host = "unknown.localhost"
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != status {
				t.Fatalf("status = %d, want %d", resp.StatusCode, status)
			}
			const want = "default-src 'none'; sandbox; frame-ancestors 'none'; form-action 'none'; base-uri 'none'"
			if got := resp.Header.Get("Content-Security-Policy"); got != want {
				t.Errorf("error page policy = %q, want %q", got, want)
			}
		})
	}
}

func TestAccessRefusesServiceWorkerScriptsBeforeProxying(t *testing.T) {
	var hits atomic.Int32
	upstream := serveTestTool(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/javascript")
		io.WriteString(w, "// tool script")
	}))
	server := proxyAccessTo(t, upstream)
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	for _, tc := range []struct {
		name   string
		header http.Header
		want   int
	}{
		{"service worker header", http.Header{"Service-Worker": {"script"}}, 403},
		{"empty service worker header", http.Header{"Service-Worker": {""}}, 403},
		{"fetch destination", http.Header{"Sec-Fetch-Dest": {"serviceworker"}}, 403},
		{"repeated destination", http.Header{"Sec-Fetch-Dest": {"script", "ServiceWorker"}}, 403},
		{"combined destinations", http.Header{"Sec-Fetch-Dest": {"script, serviceworker"}}, 403},
		{"ordinary script", http.Header{"Sec-Fetch-Dest": {"script"}}, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := newToolRequest(t, server, "/script.js")
			for key, values := range tc.header {
				req.Header[key] = values
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Errorf("status = %d, want %d", resp.StatusCode, tc.want)
			}
			if tc.want == 403 && (resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("WWW-Authenticate") != "") {
				t.Error("service worker refusal must be uncacheable and must not challenge")
			}
		})
	}
	if got := hits.Load(); got != 1 {
		t.Errorf("tool received %d requests, want only the ordinary script", got)
	}
}

func TestAccessLimitsWorkersToBlobURLs(t *testing.T) {
	upstream := serveTestTool(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Security-Policy", "worker-src 'self' blob:")
		io.WriteString(w, "editor")
	}))
	server := proxyAccessTo(t, upstream)
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	req := newToolRequest(t, server, "/")
	req.Host = "editor.sandbox.localhost:7000"
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	policies := resp.Header.Values("Content-Security-Policy")
	if len(policies) != 2 || policies[0] != "worker-src 'self' blob:" {
		t.Fatalf("expected the tool and gateway policies, got %v", policies)
	}
	for _, directive := range []string{"worker-src blob:", "script-src 'self' 'unsafe-inline' 'unsafe-eval' blob:", "connect-src 'self' ws://editor.sandbox.localhost:7000"} {
		if !strings.Contains(policies[1], "; "+directive+";") {
			t.Errorf("missing directive %q in %q", directive, policies[1])
		}
	}
}

func TestAccessKeepsBrowserRestrictionsOnToolResponses(t *testing.T) {
	upstream := serveTestTool(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Proxy-Authorization") != "" {
			t.Error("the gateway forwarded credentials to the tool")
		}
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Header().Set("Content-Security-Policy", "script-src 'none'")
		w.Header().Set("WWW-Authenticate", `Basic realm="prompt-jail"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	server := proxyAccessTo(t, upstream)
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	req := newToolRequest(t, server, "/")
	req.Host = "editor.sandbox.localhost:7000"
	req.Header.Set("Proxy-Authorization", "Basic dGVzdDpub3QtYS1jcmVkZW50aWFs")
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized || response.Header.Get("WWW-Authenticate") != "" {
		t.Errorf("tool status and challenge = %d, %q, want 401 with no challenge", response.StatusCode, response.Header.Get("WWW-Authenticate"))
	}
	if policy := response.Header.Values("Cache-Control"); len(policy) != 1 || policy[0] != "no-store" {
		t.Errorf("Cache-Control = %v, want only no-store", policy)
	}
	policies := response.Header.Values("Content-Security-Policy")
	if len(policies) != 2 || policies[0] != "script-src 'none'" ||
		!strings.Contains(policies[1], "default-src 'self'") ||
		!strings.Contains(policies[1], "connect-src 'self' ws://editor.sandbox.localhost:7000") ||
		!strings.Contains(policies[1], "form-action 'self'") ||
		!strings.Contains(policies[1], "frame-ancestors 'self'") ||
		!strings.Contains(policies[1], "base-uri 'self'") ||
		!strings.Contains(policies[1], "webrtc 'block'") {
		t.Errorf("the tool's CSP and the gateway's outbound restrictions did not both survive: %v", policies)
	}
	if value := response.Header.Get("X-DNS-Prefetch-Control"); value != "off" {
		t.Errorf("X-DNS-Prefetch-Control = %q, want off", value)
	}
}

func TestAccessRemovesBrowserReportingButKeepsToolRestrictions(t *testing.T) {
	const policy = "Content-Security-Policy"
	reportHeaders := []string{"Reporting-Endpoints", "Report-To", "NEL", "Content-Security-Policy-Report-Only"}
	upstream := serveTestTool(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for _, name := range reportHeaders {
			w.Header().Set(name, "tool-reporting")
		}
		w.Header().Add(policy, "script-src 'none'; Report-Uri /reports; img-src 'self'")
		w.Header().Add(policy, "REPORT-TO\tgroup; object-src 'none', report-uri /reports; font-src 'self'")
		w.Header().Add(policy, "report-to group")
		w.WriteHeader(http.StatusProcessing)
		w.WriteHeader(http.StatusOK)
	}))
	server := proxyAccessTo(t, upstream)
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	check := func(status int, header http.Header) {
		for _, name := range reportHeaders {
			if header.Values(name) != nil {
				t.Errorf("status %d forwarded %s", status, name)
			}
		}
		got := strings.Join(header.Values(policy), ", ")
		if strings.Contains(strings.ToLower(got), "report-") ||
			!strings.HasPrefix(got, "script-src 'none'; img-src 'self', object-src 'none', font-src 'self'") {
			t.Errorf("status %d should keep the tool's restrictions without reporting directives, got %q", status, got)
		}
	}
	req := newToolRequest(t, server, "/")
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		Got1xxResponse: func(code int, header textproto.MIMEHeader) error {
			check(code, http.Header(header))
			return nil
		},
	}))
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	check(response.StatusCode, response.Header)
}

func TestAccessToolResponseStaysUncacheableAfterEarlyHints(t *testing.T) {
	upstream := serveTestTool(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusProcessing)
		w.Header().Set("Link", "</editor.css>; rel=preload; as=style")
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Del("Link")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Header().Set("Last-Modified", "Wed, 01 Jan 2025 00:00:00 GMT")
		io.WriteString(w, "editor")
	}))
	server := proxyAccessTo(t, upstream)
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	var processing, earlyHints atomic.Bool
	request := newToolRequest(t, server, "/")
	request = request.WithContext(httptrace.WithClientTrace(request.Context(), &httptrace.ClientTrace{
		Got1xxResponse: func(code int, _ textproto.MIMEHeader) error {
			switch code {
			case http.StatusProcessing:
				processing.Store(true)
			case http.StatusEarlyHints:
				earlyHints.Store(true)
			}
			return nil
		},
	}))
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if earlyHints.Load() || !processing.Load() {
		t.Errorf("forwarded Early Hints = %v, Processing = %v, want only Processing", earlyHints.Load(), processing.Load())
	}
	if policy := response.Header.Values("Cache-Control"); response.StatusCode != http.StatusOK || len(policy) != 1 || policy[0] != "no-store" {
		t.Errorf("final status and cache policy = %d, %v, want 200 and only no-store", response.StatusCode, policy)
	}
}

func newTestTool(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 3)})
	if err != nil {
		t.Fatal(err)
	}
	return &httptest.Server{Listener: listener, Config: &http.Server{Handler: handler}}
}

func serveTestTool(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	server := newTestTool(t, handler)
	server.Start()
	t.Cleanup(server.Close)
	return server
}

func TestAccessRefusesTheAgentContainerAsAnInboundClient(t *testing.T) {
	config := testConfig()
	server := listenAccess(t, config)
	dialer := net.Dialer{
		LocalAddr: &net.TCPAddr{IP: net.IP(config.AgentContainer.AsSlice())},
		Timeout:   5 * time.Second,
	}
	conn, err := dialer.DialContext(t.Context(), "tcp", server.Address().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	_, err = conn.Read(make([]byte, 1))
	if err != io.EOF {
		t.Errorf("agent container connection read = %v, want the gateway to close it before HTTP", err)
	}
}

func TestWorkstationListenerForwardsPeerAddress(t *testing.T) {
	upstream := serveTestTool(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, r.Header.Get("X-Forwarded-For"))
	}))
	server := proxyAccessTo(t, upstream)
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DialContext: (&net.Dialer{LocalAddr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)}}).DialContext}}
	defer client.CloseIdleConnections()
	req := newToolRequest(t, server, "/")
	req.Header.Set("X-Forwarded-For", "192.0.2.1")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	peer, err := io.ReadAll(resp.Body)
	if err != nil || string(peer) != "127.0.0.1" {
		t.Errorf("forwarded peer = %q, %v", peer, err)
	}
}
