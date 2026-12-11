package gateway

import (
	"io"
	"net/http"
	"net/netip"
	"testing"

	"golang.org/x/net/dns/dnsmessage"
)

func TestWorkstationServiceUsesOnlyItsNamedPort(t *testing.T) {
	const alias = "model.workstation.internal"
	for _, mode := range []NetworkMode{ModeAllowList, ModeFull} {
		t.Run(string(mode), func(t *testing.T) {
			world := &outside{}
			host := startRawHost(t)
			port := unusedGatewayPort(t)
			destination := netip.AddrPortFrom(netip.MustParseAddr("192.0.2.7"), port)
			world.serve(destination.String(), host.address)
			world.resolvesTo("other.example", "192.0.2.7")
			world.serve("192.0.2.7:80", startHTTPHost(t))
			g := startConfiguredGateway(t, world, Config{
				Mode: mode, AllowList: allowList(t, alias, "unknown.workstation.internal", "other.example"),
				EgressAudit:         io.Discard,
				WorkstationServices: []WorkstationService{{Name: "Model", Destination: destination}},
			})

			allowed := ask(t, g, "udp", query{name: alias + ".", qtype: dnsmessage.TypeA})
			if allowed.RCode != dnsmessage.RCodeSuccess || len(allowed.Answers) != 1 {
				t.Errorf("DNS reply for the workstation service = %v, want the gateway's address", allowed)
			}
			unknown := ask(t, g, "tcp", query{name: "unknown.workstation.internal.", qtype: dnsmessage.TypeA})
			if unknown.RCode != dnsmessage.RCodeNameError {
				t.Errorf("DNS reply for an unknown workstation name = %v, want NXDOMAIN", unknown)
			}
			status, _ := request(t, g, "GET / HTTP/1.1\r\nHost: "+alias+"\r\n\r\n")
			if status != http.StatusForbidden {
				t.Errorf("HTTP to the internal name = %d, want 403", status)
			}
			world.expectUntouched(t)

			for _, endpoint := range g.Endpoints() {
				if endpoint.Service == ServiceWorkstation && endpoint.Address.Port() != port {
					t.Errorf("another port %v was opened for the workstation service", endpoint.Address)
				}
			}
			sendThroughPort(t, g, ServiceWorkstation, port, host)
			status, _ = request(t, g, "GET / HTTP/1.1\r\nHost: other.example\r\n\r\n")
			if status != http.StatusBadGateway {
				t.Errorf("HTTP request for an alternate name resolving to the workstation = %d, want 502", status)
			}
			world.expectReached(t, "connect "+destination.String(), "lookup other.example.")
		})
	}
}
