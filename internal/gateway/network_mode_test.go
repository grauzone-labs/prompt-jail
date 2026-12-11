package gateway

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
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

func TestNetworkModeFullRequiresAnExplicitGrantForPrivateDestinations(t *testing.T) {
	world := &outside{}
	host := startHTTPHost(t)
	for _, address := range []string{"10.0.2.2", "100.64.1.1", "198.18.1.1", "fc00::1"} {
		world.serve(netip.AddrPortFrom(netip.MustParseAddr(address), 80).String(), host)
	}
	world.resolvesTo("unlisted.example",
		"10.0.2.2", "100.64.1.1", "198.18.1.1", "fc00::1",
		"192.0.2.1", "198.51.100.1", "203.0.113.1", "2001:db8::1", "3fff::1",
		"100::1", "100:0:0:1::1", "2001:2::1", "2001:10::1", "2001:20::1", "5f00::1",
	)
	world.resolvesTo("granted.example", "10.0.2.2")
	g := startConfiguredGateway(t, world, Config{Mode: ModeFull, EgressAudit: io.Discard,
		AllowList: allowList(t, "granted.example"),
	})
	var privateRefusal string
	for _, tc := range []struct {
		host string
		want int
	}{
		{"unlisted.example", http.StatusBadGateway},
		{"missing.example", http.StatusBadGateway},
		{"granted.example", http.StatusOK},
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
	world.expectReached(t, "lookup unlisted.example.", "lookup missing.example.", "lookup granted.example.", "connect 10.0.2.2:80")
}

func TestContainerRuntimeAliasesAreReserved(t *testing.T) {
	world := &outside{}
	g := startConfiguredGateway(t, world, Config{Mode: ModeFull, EgressAudit: io.Discard})
	for _, name := range []string{
		"host.containers.internal", "host.docker.internal", "gateway.containers.internal", "gateway.docker.internal",
	} {
		t.Run(name, func(t *testing.T) {
			world.resolvesTo(name, "93.184.216.34")
			for _, transport := range transports {
				answer := ask(t, g, transport, query{name: name + ".", qtype: dnsmessage.TypeA})
				if answer.RCode != dnsmessage.RCodeNameError {
					t.Errorf("%s DNS code = %v, want NXDOMAIN", transport, answer.RCode)
				}
			}
			status, body := request(t, g, "GET / HTTP/1.1\r\nHost: "+name+"\r\n\r\n")
			if status != http.StatusForbidden || !strings.Contains(body, "reserved for dedicated workstation service ports") {
				t.Errorf("HTTP refusal = %d %q, want 403 explaining the reservation", status, body)
			}
			_, err := ParseAllowList(strings.NewReader(strings.ToUpper(name) + ".\n"))
			if err == nil || !strings.Contains(err.Error(), "is reserved for workstation services") {
				t.Errorf("allow-list error = %v, want an explanation of the reservation", err)
			}
		})
	}
	world.expectUntouched(t)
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
