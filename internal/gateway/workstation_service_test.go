package gateway

import (
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"testing"

	"golang.org/x/net/dns/dnsmessage"
)

func TestWorkstationServiceUsesOnlyItsNamedPort(t *testing.T) {
	const alias = "model.workstation.internal"
	for _, tc := range []struct {
		mode    NetworkMode
		address string
	}{
		{ModeAllowList, "192.0.2.7"},
		{ModeFull, "192.0.2.7"},
		{ModeAllowList, "169.254.1.2"},
		{ModeFull, "169.254.1.2"},
	} {
		t.Run(string(tc.mode)+"/"+tc.address, func(t *testing.T) {
			world := &outside{}
			host := startRawHost(t)
			port := unusedGatewayPort(t)
			destination := netip.AddrPortFrom(netip.MustParseAddr(tc.address), port)
			world.serve(destination.String(), host.address)
			world.resolvesTo("other.example", destination.Addr().String())
			world.serve(netip.AddrPortFrom(destination.Addr(), 80).String(), startHTTPHost(t))
			g := startConfiguredGateway(t, world, Config{
				Mode: tc.mode, AllowList: allowList(t, alias, "unknown.workstation.internal", "other.example"),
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
				if endpoint.Service != ServiceWorkstation {
					continue
				}
				if endpoint.Address.Port() != port {
					t.Errorf("another port %v was opened for the workstation service", endpoint.Address)
				}
				if want := fmt.Sprintf("%s:%d at %v", alias, port, destination); endpoint.Target != want {
					t.Errorf("announced workstation target = %q, want %q", endpoint.Target, want)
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

func TestKnownIPv6TranslationsPreserveTheWorkstationAddressReservation(t *testing.T) {
	g := &Gateway{workstationAddresses: map[netip.Addr]struct{}{netip.MustParseAddr("192.0.2.7"): {}}}
	for _, address := range []string{"64:ff9b::c000:207", "2002:c000:207::1", "::ffff:0:c000:207"} {
		if !g.isWorkstationAddress(netip.MustParseAddr(address)) {
			t.Errorf("%s represents the reserved workstation address", address)
		}
	}
}
