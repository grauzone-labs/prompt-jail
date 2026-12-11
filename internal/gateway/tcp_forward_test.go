package gateway

import (
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"syscall"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// startDedicatedTestGateway retries the handoff of freshly chosen ports
// from the test's reservations to listeners opened by the gateway.
func startDedicatedTestGateway(t *testing.T, count int, launch func([]uint16) (*Gateway, error)) *Gateway {
	t.Helper()
	for range 5 {
		var listeners []*net.TCPListener
		var ports []uint16
		for range count {
			listener, err := net.ListenTCP("tcp", net.TCPAddrFromAddrPort(netip.AddrPortFrom(loopback, 0)))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { listener.Close() })
			listeners = append(listeners, listener)
			ports = append(ports, boundTo(listener).Port())
		}
		for _, listener := range listeners {
			listener.Close()
		}
		g, err := launch(ports)
		if errors.Is(err, syscall.EADDRINUSE) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(g.Close)
		return g
	}
	t.Fatal("could not start the gateway on available dedicated ports")
	return nil
}

func TestTCPForwardUsesOnlyItsDedicatedTCPListener(t *testing.T) {
	const name = "database.example"
	world := &outside{}
	host := startRawHost(t)
	world.host(name, 5432, host.address)
	var port uint16
	g := startDedicatedTestGateway(t, 1, func(ports []uint16) (*Gateway, error) {
		port = ports[0]
		return Start(Config{
			Addresses: []netip.Addr{loopback}, Resolve: world.resolve, Connect: world.connect,
			TCPForwards: []TCPForward{{ListenPort: port, Host: "DATABASE.EXAMPLE.", Port: 5432}},
		})
	})
	for _, endpoint := range g.Endpoints() {
		if endpoint.Service == ServiceTCPForward && endpoint.Target != "database.example:5432" {
			t.Errorf("announced TCP forward target = %q, want database.example:5432", endpoint.Target)
		}
	}
	answer := ask(t, g, "udp", query{name: name + ".", qtype: dnsmessage.TypeA})
	if answer.RCode != dnsmessage.RCodeSuccess || len(answer.Answers) != 1 {
		t.Errorf("DNS reply = %v, want the gateway's address", answer)
	}
	status, _ := request(t, g, "GET / HTTP/1.1\r\nHost: database.example\r\n\r\n")
	if status != http.StatusForbidden {
		t.Errorf("HTTP status = %d, want 403", status)
	}
	world.expectUntouched(t)

	sendThroughPort(t, g, ServiceTCPForward, port, host)
	world.expectReached(t, "lookup database.example.", "connect 203.0.113.1:5432")
}

func TestDedicatedPortsShareAConnectionLimitAndAuditBothDestinations(t *testing.T) {
	var audit bytes.Buffer
	world := &outside{}
	database, workstation := startRawHost(t), startRawHost(t)
	world.host("database.example", 5432, database.address)
	limits := defaultLimits
	limits.connections = 1
	g := startDedicatedTestGateway(t, 2, func(ports []uint16) (*Gateway, error) {
		destination := netip.AddrPortFrom(netip.MustParseAddr("192.0.2.7"), ports[1])
		world.serve(destination.String(), workstation.address)
		return start(Config{
			Mode: ModeFull, EgressAudit: &audit,
			Addresses: []netip.Addr{loopback}, Resolve: world.resolve, Connect: world.connect,
			TCPForwards:         []TCPForward{{ListenPort: ports[0], Host: "database.example", Port: 5432}},
			WorkstationServices: []WorkstationService{{Name: "model", Destination: destination}},
		}, limits)
	})
	holding := connect(t, g, ServiceTCPForward)
	database.awaitConnection(t)

	waiting := connect(t, g, ServiceWorkstation)
	finishSending(t, waiting)
	waitForTrackedConnection(t, g, waiting)
	if err := waiting.SetReadDeadline(time.Now().Add(150 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	var firstByte [1]byte
	if n, err := waiting.Read(firstByte[:]); n != 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("waiting service read %d bytes, %v while the TCP forward held the place", n, err)
	}
	select {
	case <-workstation.arrived:
		t.Fatal("the workstation was reached before the TCP forward released its place")
	default:
	}
	holding.Close()
	if reply := untilClosed(t, waiting, patience); string(reply) != rawReply {
		t.Errorf("the waiting workstation connection received %q, want %q", reply, rawReply)
	}
	g.Close()
	expectEgressEvents(t, audit.Bytes(), "database.example", "model.workstation.internal")
}

func TestDedicatedPortAuditFailureStopsGatewayBeforeDialing(t *testing.T) {
	world := &outside{}
	world.host("database.example", 5432, startRawHost(t).address)
	g := startDedicatedTestGateway(t, 1, func(ports []uint16) (*Gateway, error) {
		return Start(Config{
			Mode: ModeFull, EgressAudit: unavailableAudit{},
			Addresses: []netip.Addr{loopback}, Resolve: world.resolve, Connect: world.connect,
			TCPForwards: []TCPForward{{ListenPort: ports[0], Host: "database.example", Port: 5432}},
		})
	})
	connect(t, g, ServiceTCPForward)
	expectAuditFailureBeforeForwarding(t, g, world)
}

func sendThroughPort(t *testing.T, g *Gateway, service Service, port uint16, host *rawHost) {
	t.Helper()
	conn := connect(t, g, service)
	if got := conn.RemoteAddr().(*net.TCPAddr).AddrPort().Port(); got != port {
		t.Fatalf("the gateway listens on port %d, want %d", got, port)
	}
	const sent = "\x00some TCP bytes\xff"
	if _, err := io.WriteString(conn, sent); err != nil {
		t.Fatal(err)
	}
	finishSending(t, conn)
	if reply := readAll(t, conn); reply != rawReply {
		t.Errorf("reply = %q, want %q", reply, rawReply)
	}
	if got := string(host.next(t)); got != sent {
		t.Errorf("upstream received %q, want %q", got, sent)
	}
}
