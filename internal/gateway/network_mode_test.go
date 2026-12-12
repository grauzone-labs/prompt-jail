package gateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

func startConfiguredGateway(t *testing.T, world *outside, config Config) *Gateway {
	t.Helper()
	config.Addresses = []netip.Addr{loopback}
	config.Resolve = world.resolve
	config.Connect = world.connect
	g, err := Start(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Close)
	return g
}

func TestNetworkModeNoneBlocksAllowedNames(t *testing.T) {
	world := &outside{}
	world.host("allowed.example", 80, startHTTPHost(t))
	world.host("allowed.example", 443, startRawHost(t).address)
	g := startConfiguredGateway(t, world, Config{Mode: ModeNone, AllowList: allowList(t, "allowed.example")})

	for _, transport := range transports {
		answer := ask(t, g, transport, query{name: "allowed.example.", qtype: dnsmessage.TypeA})
		if answer.RCode != dnsmessage.RCodeNameError {
			t.Errorf("%s DNS code = %v, want NXDOMAIN", transport, answer.RCode)
		}
	}
	status, _ := request(t, g, "GET / HTTP/1.1\r\nHost: allowed.example\r\n\r\n")
	if status != http.StatusForbidden {
		t.Errorf("HTTP status = %d, want 403", status)
	}
	conn := connect(t, g, ServiceTLS)
	if _, err := conn.Write(clientHello("allowed.example")); err != nil {
		t.Fatal(err)
	}
	untilClosed(t, conn, promptly)
	world.expectUntouched(t)
}

func TestNetworkModeFullForwardsNamesAndAuditsThem(t *testing.T) {
	const name = "unlisted.example"
	// The fake network directs this public address to loopback.
	const address = "93.184.216.34"
	world := &outside{}
	world.resolvesTo(name, address)
	world.serve(address+":80", startHTTPHost(t))
	tlsHost := startTLSHost(t, name)
	world.serve(address+":443", tlsHost.address)
	audit, err := os.CreateTemp(t.TempDir(), "egress-audit")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { audit.Close() })
	g := startConfiguredGateway(t, world, Config{Mode: ModeFull, EgressAudit: audit})

	for _, transport := range transports {
		answer := ask(t, g, transport, query{name: name + ".", qtype: dnsmessage.TypeA})
		if answer.RCode != dnsmessage.RCodeSuccess || len(answer.Answers) != 1 {
			t.Errorf("%s DNS reply = %v, want the gateway's address", transport, answer)
		}
	}
	world.expectUntouched(t)
	status, _ := request(t, g, "GET /private-path HTTP/1.1\r\nHost: UNLISTED.EXAMPLE.\r\n\r\n")
	if status != http.StatusOK {
		t.Errorf("HTTP status = %d, want 200", status)
	}
	if t.Failed() {
		return
	}
	session := tls.Client(connect(t, g, ServiceTLS), &tls.Config{ServerName: name, RootCAs: tlsHost.trust()})
	if reply := say(t, session, "hello"); reply != name+" heard: hello\n" {
		t.Errorf("TLS reply = %q", reply)
	}
	world.expectReached(t,
		"lookup unlisted.example.", "connect "+address+":80",
		"lookup unlisted.example.", "connect "+address+":443")
	content, err := os.ReadFile(audit.Name())
	if err != nil {
		t.Fatal(err)
	}
	expectEgressEvents(t, content, name, name)
}

func expectEgressEvents(t *testing.T, content []byte, hosts ...string) {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.DisallowUnknownFields()
	for _, name := range hosts {
		var event struct {
			Event string
			Host  string
			At    time.Time
		}
		if err := decoder.Decode(&event); err != nil {
			t.Fatalf("audit event: %v", err)
		}
		if event.Event != "egress" || event.Host != name || event.At.IsZero() || event.At.Location() != time.UTC {
			t.Errorf("audit event = %+v, want a timestamped egress event for %s", event, name)
		}
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		t.Errorf("audit event file contains extra data: %q", content)
	}
}

func TestNetworkModeFullRequiresAnExplicitGrantForNonPublicDestinations(t *testing.T) {
	world := &outside{}
	host := startHTTPHost(t)
	for _, address := range []string{"10.0.2.2", "100.64.1.1", "198.18.1.1", "fc00::1", "4000::1"} {
		world.serve(netip.AddrPortFrom(netip.MustParseAddr(address), 80).String(), host)
	}
	world.resolvesTo("unlisted.example",
		"10.0.2.2", "100.64.1.1", "168.63.129.16", "198.18.1.1", "fc00::1",
		"192.0.2.1", "198.51.100.1", "203.0.113.1", "2001:db8::1", "3fff::1",
		"100::1", "100:0:0:1::1", "2001:2::1", "2001:10::1", "2001:20::1", "5f00::1",
		"4000::1", "1000::1", "e000::1", "::1:0:0:1",
	)
	world.resolvesTo("granted.example", "10.0.2.2")
	world.resolvesTo("granted-v6.example", "4000::1")
	g := startConfiguredGateway(t, world, Config{Mode: ModeFull, EgressAudit: io.Discard,
		AllowList: allowList(t, "granted.example", "granted-v6.example"),
	})
	var privateRefusal string
	for _, tc := range []struct {
		host string
		want int
	}{
		{"unlisted.example", http.StatusBadGateway},
		{"missing.example", http.StatusBadGateway},
		{"granted.example", http.StatusOK},
		{"granted-v6.example", http.StatusOK},
	} {
		status, body := request(t, g, "GET / HTTP/1.1\r\nHost: "+tc.host+"\r\n\r\n")
		if status != tc.want {
			t.Errorf("HTTP to %s = %d, want %d", tc.host, status, tc.want)
		}
		if tc.want == http.StatusBadGateway && !strings.Contains(body, "For HTTP or TLS access to a non-public address, add an allow-list entry") {
			t.Errorf("HTTP refusal for %s = %q, want the non-public address grant option", tc.host, body)
		}
		switch tc.host {
		case "unlisted.example":
			privateRefusal = body
		case "missing.example":
			if want := strings.ReplaceAll(privateRefusal, "unlisted.example", tc.host); body != want {
				t.Errorf("refusal for the missing name = %q, want the same reason as for a private destination", body)
			}
		}
	}
	world.expectReached(t, "lookup unlisted.example.", "lookup missing.example.",
		"lookup granted.example.", "connect 10.0.2.2:80",
		"lookup granted-v6.example.", "connect [4000::1]:80")
}

func TestContainerRuntimeAliasesAreReserved(t *testing.T) {
	world := &outside{}
	g := startConfiguredGateway(t, world, Config{Mode: ModeFull, EgressAudit: io.Discard})
	for _, name := range []string{
		"host.containers.internal", "host.docker.internal", "gateway.containers.internal", "gateway.docker.internal",
	} {
		t.Run(name, func(t *testing.T) {
			// A fake answer distinguished from addresses in documentation ranges.
			world.resolvesTo(name, "93.184.216.34")
			for _, transport := range transports {
				answer := ask(t, g, transport, query{name: name + ".", qtype: dnsmessage.TypeA})
				if answer.RCode != dnsmessage.RCodeNameError {
					t.Errorf("%s DNS code = %v, want NXDOMAIN", transport, answer.RCode)
				}
			}
			status, body := request(t, g, "GET / HTTP/1.1\r\nHost: "+name+"\r\n\r\n")
			if status != http.StatusForbidden || !strings.Contains(body, "is a reserved container runtime alias") ||
				!strings.Contains(body, "configure a workstation service") {
				t.Errorf("HTTP refusal = %d %q, want 403 explaining the reservation", status, body)
			}
			_, err := ParseAllowList(strings.NewReader(strings.ToUpper(name) + ".\n"))
			if err == nil || !strings.Contains(err.Error(), "is a reserved container runtime alias") {
				t.Errorf("allow-list error = %v, want an explanation of the reservation", err)
			}
		})
	}
	world.expectUntouched(t)
}

func TestLoopbackNamesAreRefusedBeforeAuditOrLookup(t *testing.T) {
	world := &outside{}
	var audit bytes.Buffer
	g := startConfiguredGateway(t, world, Config{Mode: ModeFull, EgressAudit: &audit})
	for _, name := range []string{"localhost", "db.localhost"} {
		for _, transport := range transports {
			answer := ask(t, g, transport, query{name: name + ".", qtype: dnsmessage.TypeA})
			if answer.RCode != dnsmessage.RCodeNameError {
				t.Errorf("%s DNS code for %s = %v, want NXDOMAIN", transport, name, answer.RCode)
			}
		}
		status, detail := request(t, g, "GET / HTTP/1.1\r\nHost: "+name+"\r\n\r\n")
		if status != http.StatusForbidden || !strings.Contains(detail, "points to loopback") {
			t.Errorf("HTTP to %s = %d %q, want a 403 loopback refusal", name, status, detail)
		}
	}
	g.Close()
	world.expectUntouched(t)
	expectEgressEvents(t, audit.Bytes())
}

func TestOutboundAccessDecidesNameAccessAndDNSAnswers(t *testing.T) {
	outbound := outboundAccess{
		allowList: allowList(t, "listed.example"),
		dedicatedNames: map[string]struct{}{
			"forward.example": {}, "model.workstation.internal": {},
		},
	}
	for _, tc := range []struct {
		mode   NetworkMode
		name   string
		access hostAccess
		dns    bool
	}{
		{ModeNone, "listed.example", hostBlockedByMode, false},
		{ModeNone, "model.workstation.internal", hostBlockedByMode, false},
		{ModeAllowList, "LISTED.EXAMPLE.", hostExplicitlyAllowed, true},
		{ModeAllowList, "unlisted.example", hostUnlisted, false},
		{ModeAllowList, "forward.example", hostUnlisted, true},
		{ModeAllowList, "Model.Workstation.Internal.", hostWorkstationService, true},
		{ModeFull, "listed.example", hostExplicitlyAllowed, true},
		{ModeFull, "unlisted.example", hostPublicOnly, true},
		{ModeFull, "unconfigured.workstation.internal", hostWorkstationName, false},
		{ModeFull, "host.containers.internal", hostContainerAlias, false},
		{ModeFull, "sub.host.containers.internal", hostPublicOnly, true},
		{ModeFull, "db.localhost", hostLoopbackName, false},
		{ModeFull, "192.0.2.1", hostInvalid, false},
	} {
		t.Run(string(tc.mode)+"/"+tc.name, func(t *testing.T) {
			outbound.mode = tc.mode
			_, got := outbound.accessForName(tc.name)
			if got != tc.access {
				t.Errorf("access = %v, want %v", got, tc.access)
			}
			if got := outbound.answersName(tc.name); got != tc.dns {
				t.Errorf("answers DNS = %v, want %v", got, tc.dns)
			}
		})
	}
}

func TestOutboundAccessKeepsOnlyPermittedDestinations(t *testing.T) {
	workstation := netip.MustParseAddr("10.0.0.1")
	private := netip.MustParseAddr("10.0.0.2")
	public := netip.MustParseAddr("93.184.216.34")
	publicV6 := netip.MustParseAddr("2606:4700::1")
	outbound := outboundAccess{workstationAddresses: map[netip.Addr]struct{}{workstation: {}}}
	found := []netip.Addr{workstation, loopback, private, public, publicV6}
	for _, tc := range []struct {
		access hostAccess
		want   []netip.Addr
	}{
		{hostExplicitlyAllowed, []netip.Addr{private, public, publicV6}},
		{hostPublicOnly, []netip.Addr{public, publicV6}},
	} {
		got, err := outbound.destinations(found, nil, tc.access)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("destinations with access %v = %v, %v, want %v", tc.access, got, err, tc.want)
		}
	}
}

func TestNetworkModeNoneLeavesDedicatedPortsClosed(t *testing.T) {
	first, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	port := first.Addr().(*net.TCPAddr).AddrPort().Port()
	workstationPort := second.Addr().(*net.TCPAddr).AddrPort().Port()
	world := &outside{}
	g := startConfiguredGateway(t, world, Config{Mode: ModeNone,
		TCPForwards: []TCPForward{{ListenPort: port, Host: "db.example", Port: 5432}},
		WorkstationServices: []WorkstationService{{
			Name: "model", Destination: netip.AddrPortFrom(netip.MustParseAddr("192.0.2.7"), workstationPort),
		}},
	})
	for _, endpoint := range g.Endpoints() {
		if endpoint.Service == ServiceTCPForward || endpoint.Service == ServiceWorkstation {
			t.Errorf("none mode opened a dedicated endpoint: %v", endpoint)
		}
	}
	for _, name := range []string{"db.example.", "model.workstation.internal."} {
		answer := ask(t, g, "udp", query{name: name, qtype: dnsmessage.TypeA})
		if answer.RCode != dnsmessage.RCodeNameError {
			t.Errorf("DNS reply for %s = %v, want NXDOMAIN", name, answer.RCode)
		}
	}
	world.expectUntouched(t)
}

func TestNetworkModeFullStillRefusesEncryptedClientHello(t *testing.T) {
	world := &outside{}
	world.host("unlisted.example", 443, startRawHost(t).address)
	g := startConfiguredGateway(t, world, Config{Mode: ModeFull, EgressAudit: io.Discard})
	conn := connect(t, g, ServiceTLS)
	sent := clientHelloWithExtensions(
		serverNames(hostNameEntry("unlisted.example")),
		greaseECHExtension(),
	)
	if _, err := conn.Write(sent); err != nil {
		t.Fatal(err)
	}
	if got := untilClosed(t, conn, promptly); len(got) != 0 {
		t.Errorf("the gateway answered %x, want it to close without sending bytes", got)
	}
	world.expectUntouched(t)
}

type unavailableAudit struct{}

func (unavailableAudit) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestAuditFailureStopsGatewayBeforeForwarding(t *testing.T) {
	world := &outside{}
	world.host("unlisted.example", 80, startHTTPHost(t))
	g := startConfiguredGateway(t, world, Config{Mode: ModeFull, EgressAudit: unavailableAudit{}})
	conn := connect(t, g, ServiceHTTP)
	if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: unlisted.example\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	expectAuditFailureBeforeForwarding(t, g, world)
}

func expectAuditFailureBeforeForwarding(t *testing.T, g *Gateway, world *outside) {
	t.Helper()
	select {
	case <-g.Failed():
		if !errors.Is(g.Err(), io.ErrClosedPipe) {
			t.Errorf("gateway failure = %v, want the audit write error", g.Err())
		}
	case <-time.After(patience):
		t.Fatal("the gateway did not stop after writing the outbound audit event failed")
	}
	world.expectUntouched(t)
}

type pausedAudit struct {
	bytes.Buffer
	writing chan struct{}
	release chan struct{}
	partial bool
}

func (w *pausedAudit) Write(p []byte) (int, error) {
	if w.Len() == 0 {
		close(w.writing)
		<-w.release
		if w.partial {
			w.WriteByte(p[0])
			return 1, io.ErrShortWrite
		}
	}
	return w.Buffer.Write(p)
}

func (audit *pausedAudit) waitForWrite(t *testing.T) {
	t.Helper()
	select {
	case <-audit.writing:
	case <-time.After(patience):
		close(audit.release)
		t.Fatal("first audit attempt did not start writing")
	}
}

func TestShutdownSkipsQueuedAuditWrites(t *testing.T) {
	audit := &pausedAudit{writing: make(chan struct{}), release: make(chan struct{})}
	g := startConfiguredGateway(t, &outside{}, Config{Mode: ModeFull, EgressAudit: audit})
	g.run(func() { g.auditEgress("first.example") })
	audit.waitForWrite(t)
	// The first write succeeds after cancellation. Only shutdown can
	// prevent the next attempt from writing a second event.
	queued := make(chan bool, 1)
	g.run(func() { queued <- g.auditEgress("queued.example") })
	g.stop()
	close(audit.release)
	g.Close()
	if <-queued || !strings.Contains(audit.String(), "first.example") || bytes.Count(audit.Bytes(), []byte{'\n'}) != 1 {
		t.Errorf("want only the in-flight event after shutdown, got %q", audit.String())
	}
}

// auditGatewayWithPausedShutdown isolates audit writes from the listeners.
// Hold cancellation so the next attempt must see the write failure itself.
func auditGatewayWithPausedShutdown(t *testing.T, audit io.Writer) (*Gateway, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	resume := make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(release)
	return &Gateway{
		egressAudit: audit,
		ctx:         ctx,
		failed:      make(chan struct{}),
		cancel: func() {
			<-resume
			cancel()
		},
	}, release
}

func TestAuditFailurePreventsAppendingToAPartialRecord(t *testing.T) {
	audit := &pausedAudit{partial: true, writing: make(chan struct{}), release: make(chan struct{})}
	g, resumeShutdown := auditGatewayWithPausedShutdown(t, audit)
	first := make(chan bool, 1)
	go func() { first <- g.auditEgress("first.example") }()
	audit.waitForWrite(t)
	queued := make(chan bool, 1)
	contended := make(chan struct{})
	go func() {
		// Check the first writer still owns the lock when this attempt
		// arrives. Either scheduling order after release must be safe.
		if g.auditMu.TryLock() {
			g.auditMu.Unlock()
			t.Error("audit lock was free during a partial write")
		}
		close(contended)
		queued <- g.auditEgress("queued.example")
	}()
	<-contended
	close(audit.release)
	select {
	case ok := <-queued:
		if ok {
			t.Error("queued attempt was allowed after a partial write")
		}
	case <-time.After(patience):
		t.Fatal("queued attempt waited for shutdown instead of observing the failed write")
	}
	resumeShutdown()
	select {
	case ok := <-first:
		if ok || !errors.Is(g.Err(), io.ErrShortWrite) {
			t.Fatalf("partial audit write did not stop the gateway: %v", g.Err())
		}
	case <-time.After(patience):
		t.Fatal("first audit attempt did not finish")
	}
	if audit.Len() != 1 {
		t.Errorf("another attempt appended to the partial record: %q", audit.String())
	}
}

func TestTailnetAddressesStayOutsideExplicitGrants(t *testing.T) {
	for _, addr := range []string{"100.64.0.1", "100.127.255.255", "fd7a:115c:a1e0::1", "64:ff9b::6440:1", "2002:6440:1::1"} {
		t.Run(addr, func(t *testing.T) {
			world := &outside{}
			world.resolvesTo("allowed.example", addr)
			cfg := Config{Tailscale: true, AllowList: allowList(t, "allowed.example")}
			g := startConfiguredGateway(t, world, cfg)
			status, body := request(t, g, "GET / HTTP/1.1\r\nHost: allowed.example\r\n\r\n")
			if !strings.Contains(body, "reserved for the tailnet") {
				t.Error("missing reason for refusal")
			}
			if status != 502 {
				t.Errorf("status = %d, want 502", status)
			}
			world.expectReached(t, "lookup allowed.example.")
			if !g.ReservesAddress(netip.MustParseAddr(addr)) {
				t.Error("tailnet address available for inbound configuration")
			}
		})
	}
}

func TestTailnetCannotBeAWorkstationService(t *testing.T) {
	cfg := Config{
		Tailscale: true, Addresses: []netip.Addr{loopback},
		WorkstationServices: []WorkstationService{{Name: "model", Destination: netip.MustParseAddrPort("100.64.1.1:11434")}},
	}
	g, err := Start(cfg)
	if g != nil {
		g.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "tailnet") {
		t.Fatalf("expected a tailnet reservation, got %v", err)
	}
}

func TestTailnetCannotBeATCPForward(t *testing.T) {
	world := &outside{}
	world.resolvesTo("db.example", "fd7a:115c:a1e0::1")
	g := startDedicatedTestGateway(t, 1, func(ports []uint16) (*Gateway, error) {
		return Start(Config{
			Tailscale: true, Mode: ModeFull, EgressAudit: io.Discard,
			Addresses: []netip.Addr{loopback}, Resolve: world.resolve, Connect: world.connect,
			TCPForwards: []TCPForward{{ListenPort: ports[0], Host: "db.example", Port: 5432}},
		})
	})
	conn := connect(t, g, ServiceTCPForward)
	untilClosed(t, conn, promptly)
	world.expectReached(t, "lookup db.example.")
}

func TestTailnetCannotBeAnEgressListener(t *testing.T) {
	g, err := Start(Config{Tailscale: true, Addresses: []netip.Addr{netip.MustParseAddr("100.64.1.1")}})
	if g != nil {
		g.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "tailnet") {
		t.Fatalf("expected a tailnet reservation before bind, got %v", err)
	}
}
