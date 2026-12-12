package gateway

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"testing"

	"golang.org/x/net/dns/dnsmessage"
)

func TestWorkstationServiceUsesOnlyItsNamedPort(t *testing.T) {
	const alias = "model.workstation.internal"
	for _, tc := range []struct {
		mode     NetworkMode
		address  string
		resolved string
	}{
		{ModeAllowList, "192.0.2.7", "192.0.2.7"},
		{ModeFull, "192.0.2.7", "192.0.2.7"},
		{ModeAllowList, "169.254.1.2", "169.254.1.2"},
		{ModeFull, "169.254.1.2", "169.254.1.2"},
		{ModeAllowList, "64:ff9b::5db8:d822", "93.184.216.34"},
		{ModeFull, "64:ff9b::5db8:d822", "93.184.216.34"},
	} {
		t.Run(string(tc.mode)+"/"+tc.address, func(t *testing.T) {
			world := &outside{}
			host := startRawHost(t)
			address := netip.MustParseAddr(tc.address)
			world.resolvesTo("other.example", tc.resolved)
			world.serve(netip.AddrPortFrom(netip.MustParseAddr(tc.resolved), 80).String(), startHTTPHost(t))
			var destination netip.AddrPort
			g := startDedicatedTestGateway(t, 2, func(ports []uint16) (*Gateway, error) {
				destination = netip.AddrPortFrom(address, ports[0])
				world.serve(destination.String(), host.address)
				return Start(Config{
					Mode: tc.mode, AllowList: allowList(t, "other.example"),
					EgressAudit: io.Discard, Addresses: []netip.Addr{loopback}, Resolve: world.resolve, Connect: world.connect,
					TCPForwards:         []TCPForward{{ListenPort: ports[1], Host: "other.example", Port: 80}},
					WorkstationServices: []WorkstationService{{Name: "Model", Destination: destination}},
				})
			})
			port := destination.Port()

			allowed := ask(t, g, "udp", query{name: alias + ".", qtype: dnsmessage.TypeA})
			if allowed.RCode != dnsmessage.RCodeSuccess || len(allowed.Answers) != 1 {
				t.Errorf("DNS reply for the workstation service = %v, want the gateway's address", allowed)
			}
			unknown := ask(t, g, "tcp", query{name: "unknown.workstation.internal.", qtype: dnsmessage.TypeA})
			if unknown.RCode != dnsmessage.RCodeNameError {
				t.Errorf("DNS reply for an unknown workstation name = %v, want NXDOMAIN", unknown)
			}
			for _, refusal := range []struct{ name, reason string }{
				{alias, "connect to its dedicated port"},
				{"unknown.workstation.internal", "no workstation service is configured"},
			} {
				status, body := request(t, g, "GET / HTTP/1.1\r\nHost: "+refusal.name+"\r\n\r\n")
				if status != http.StatusForbidden || !strings.Contains(body, refusal.reason) {
					t.Errorf("HTTP to %s = %d %q, want 403 mentioning %q", refusal.name, status, body, refusal.reason)
				}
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
			status, body := request(t, g, "GET / HTTP/1.1\r\nHost: other.example\r\n\r\n")
			if status != http.StatusBadGateway {
				t.Errorf("HTTP request for an alternate name resolving to the workstation = %d, want 502", status)
			}
			if !strings.Contains(body, "reserved workstation address") {
				t.Errorf("HTTP refusal for an alternate workstation name = %q, want the address reservation", body)
			}
			tlsConn := connect(t, g, ServiceTLS)
			if _, err := tlsConn.Write(clientHello("other.example")); err != nil {
				t.Fatal(err)
			}
			if got := untilClosed(t, tlsConn, promptly); len(got) != 0 {
				t.Errorf("TLS to the workstation received %q, want a closed connection", got)
			}
			conn := connect(t, g, ServiceTCPForward)
			if got := untilClosed(t, conn, promptly); len(got) != 0 {
				t.Errorf("TCP forward to the workstation received %q, want a closed connection", got)
			}
			want := []string{"connect " + destination.String(), "lookup other.example.", "lookup other.example.", "lookup other.example."}
			if tc.mode == ModeFull {
				world.resolvesTo("unlisted.example", tc.resolved)
				status, body := request(t, g, "GET / HTTP/1.1\r\nHost: unlisted.example\r\n\r\n")
				if status != http.StatusBadGateway ||
					!strings.Contains(body, "no permitted public address was found") ||
					strings.Contains(body, "workstation") {
					t.Errorf("HTTP to an unlisted workstation name = %d %q, want a general 502 refusal", status, body)
				}
				want = append(want, "lookup unlisted.example.")
			}
			world.expectReached(t, want...)
		})
	}
}

func TestKnownIPv6TranslationsPreserveTheWorkstationAddressReservation(t *testing.T) {
	outbound := outboundAccess{workstationAddresses: map[netip.Addr]struct{}{netip.MustParseAddr("192.0.2.7"): {}}}
	for _, address := range []string{"64:ff9b::c000:207", "2002:c000:207::1", "::ffff:0:c000:207", "::c000:207"} {
		if !outbound.isWorkstationAddress(netip.MustParseAddr(address)) {
			t.Errorf("%s represents the reserved workstation address", address)
		}
	}
}

func TestTranslatedWorkstationReservesNativeIPv4(t *testing.T) {
	forms := []netip.Addr{
		netip.MustParseAddr("93.184.216.34"),
		netip.MustParseAddr("64:ff9b::5db8:d822"),
		netip.MustParseAddr("2002:5db8:d822::1"),
		netip.MustParseAddr("::ffff:93.184.216.34"),
		netip.MustParseAddr("::ffff:0:5db8:d822"),
		netip.MustParseAddr("::5db8:d822"),
	}
	for _, configured := range forms {
		t.Run(configured.String(), func(t *testing.T) {
			var g Gateway
			err := g.configureDedicatedPorts(Config{WorkstationServices: []WorkstationService{
				{Name: "model", Destination: netip.AddrPortFrom(configured, 11434)},
			}}, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, candidate := range forms {
				for _, tc := range []struct {
					access hostAccess
					want   error
				}{
					{hostExplicitlyAllowed, workstationAddressReserved},
					{hostPublicOnly, noPermittedDestination},
				} {
					got, err := g.outbound.destinations([]netip.Addr{candidate}, nil, tc.access)
					if !errors.Is(err, tc.want) || len(got) != 0 {
						t.Errorf("destinations for %v with access %v = %v, %v, want none and %v", candidate, tc.access, got, err, tc.want)
					}
				}
			}
		})
	}
}
