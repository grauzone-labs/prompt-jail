package gateway

import (
	"io"
	"net"
	"net/http"
	"net/netip"
	"testing"

	"golang.org/x/net/dns/dnsmessage"
)

func unusedGatewayPort(t *testing.T) uint16 {
	t.Helper()
	listener, err := net.ListenTCP("tcp", net.TCPAddrFromAddrPort(netip.AddrPortFrom(loopback, 0)))
	if err != nil {
		t.Fatal(err)
	}
	port := boundTo(listener).Port()
	listener.Close()
	return port
}

func TestTCPForwardUsesOnlyItsDedicatedTCPListener(t *testing.T) {
	const name = "database.example"
	world := &outside{}
	host := startRawHost(t)
	world.host(name, 5432, host.address)
	port := unusedGatewayPort(t)
	g := startConfiguredGateway(t, world, Config{TCPForwards: []TCPForward{
		{ListenPort: port, Host: "DATABASE.EXAMPLE.", Port: 5432},
	}})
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
