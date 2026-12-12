//go:build ts_omit_logtail && ts_omit_portmapper

package main

import (
	"context"
	"crypto/rand"
	"errors"
	"net"
	"net/http/httptest"
	"net/netip"
	"os"
	"slices"
	"testing"
	"time"

	"tailscale.com/derp/derpserver"
	"tailscale.com/net/stun/stuntest"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"
	"tailscale.com/tstest/integration/testcontrol"
	"tailscale.com/types/ipproto"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"
	"tailscale.com/wgengine/filter"
	"tailscale.com/wgengine/netstack"
)

// Exercise the pinned library with fake coordination, no external relays
// and no real credentials. The handlers on the running node are deliberately
// version-specific. Recheck their semantics on upgrades (ADR 0004).
func TestTailnetOnlyServesRegisteredPorts(t *testing.T) {
	control := &testcontrol.Server{DERPMap: testRelay(t), Logf: logger.Discard}
	control.HTTPTestServer = httptest.NewUnstartedServer(control)
	control.HTTPTestServer.Start()
	defer control.HTTPTestServer.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var gateway *tsnet.Server
	endpoint, err := enroll(ctx, 7000, "/dev/shm", func(dir, name string) privateNode {
		gateway = newTailscaleNode(dir, name, rand.Text())
		gateway.ControlURL = control.HTTPTestServer.URL
		return gateway
	})
	if err != nil {
		t.Fatal("cannot start the gateway with fake coordination")
	}
	defer endpoint.node.Close()
	defer endpoint.listener.Close()
	client, err := gateway.LocalClient()
	if err != nil {
		t.Fatal("cannot inspect gateway preferences")
	}
	prefs, err := client.GetPrefs(ctx)
	if err != nil || prefs == nil || len(prefs.AdvertiseRoutes) != 0 || prefs.ExitNodeID != "" || prefs.ExitNodeIP.IsValid() {
		t.Fatal("expected a node without advertised routes or an exit node")
	}
	checkTailnetHandlers(t, gateway)

	// Give the peer a route to a stand-in for the agent container. The
	// gateway itself still advertises nothing and must reject this traffic.
	status, err := client.Status(ctx)
	if err != nil || status.Self == nil {
		t.Fatal("cannot read the gateway node status")
	}
	internal := netip.MustParseAddr("127.0.0.2")
	route := netip.PrefixFrom(internal, 32)
	control.SetSubnetRoutes(status.Self.PublicKey, []netip.Prefix{route})
	peer := newTailscaleNode(t.TempDir(), "peer", rand.Text())
	peer.ControlURL = control.HTTPTestServer.URL
	defer peer.Close()
	peerStatus, err := peer.Up(ctx)
	if err != nil {
		t.Fatal("failed to start fake peer")
	}
	target := peerStatus.Peer[status.Self.PublicKey]
	if target == nil || target.AllowedIPs == nil || !slices.Contains(target.AllowedIPs.AsSlice(), route) {
		t.Fatal("fake peer did not receive the internal test route")
	}
	v4, _ := gateway.TailscaleIPs()
	// Use only the peer's userspace stack, never the system dialer.
	fromPeer := peer.Sys().Netstack.Get().(*netstack.Impl)
	access, err := fromPeer.DialContextTCP(ctx, netip.AddrPortFrom(v4, 7000))
	if err != nil {
		t.Fatal("fake peer could not reach the registered port")
	}
	access.Close()
	checkNoForwarding(t, ctx, fromPeer, v4, netip.MustParseAddr("127.0.0.1"))
	checkNoForwarding(t, ctx, fromPeer, internal, internal)
}

func checkTailnetHandlers(t *testing.T, gateway *tsnet.Server) {
	t.Helper()
	stack, ok := gateway.Sys().Netstack.Get().(*netstack.Impl)
	if !ok || stack.GetTCPHandlerForFlow == nil || stack.GetUDPHandlerForFlow == nil {
		t.Fatal("expected tsnet to intercept TCP and UDP")
	}
	inbound := gateway.Sys().Tun.Get().GetFilter()
	if inbound == nil {
		t.Fatal("missing inbound packet filter")
	}
	v4, v6 := gateway.TailscaleIPs()
	for _, tc := range []struct{ peer, own, internal netip.Addr }{
		{netip.MustParseAddr("100.99.0.5"), v4, netip.MustParseAddr("10.0.0.2")},
		{netip.MustParseAddr("fd7a:115c:a1e0::5"), v6, netip.MustParseAddr("fd00::2")},
	} {
		for _, proto := range []ipproto.Proto{ipproto.TCP, ipproto.UDP} {
			if !tc.own.IsValid() || inbound.Check(tc.peer, tc.own, 7000, proto) != filter.Accept {
				t.Fatalf("expected the filter to allow %v to the gateway on the fake tailnet", proto)
			}
			if !inbound.Check(tc.peer, tc.internal, 7000, proto).IsDrop() {
				t.Errorf("%v to %v passed the tailnet packet filter", proto, tc.internal)
			}
		}
		src := netip.AddrPortFrom(tc.peer, 32100)
		if handle, intercept := stack.GetTCPHandlerForFlow(src, netip.AddrPortFrom(tc.own, 7000)); !intercept || handle == nil {
			t.Error("private listener did not handle its port")
		}
		// In tsnet, intercept=false falls back to forwarding. Only a nil
		// handler with intercept=true rejects an unregistered flow.
		unused := netip.AddrPortFrom(tc.own, 7001)
		if handle, intercept := stack.GetTCPHandlerForFlow(src, unused); !intercept || handle != nil {
			t.Error("unmatched TCP flow was not rejected")
		}
		if handle, intercept := stack.GetUDPHandlerForFlow(src, unused); !intercept || handle != nil {
			t.Error("unmatched UDP flow was not rejected")
		}
	}
}

// Keep actual TCP and UDP sockets open so that a fallback to forwarding
// cannot look like the successful refusal of an unused port.
func checkNoForwarding(t *testing.T, ctx context.Context, peer *netstack.Impl, destination, local netip.Addr) {
	t.Helper()
	tcp, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: local.AsSlice()})
	if err != nil {
		t.Fatal(err)
	}
	defer tcp.Close()
	udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: local.AsSlice()})
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	datagrams, err := peer.DialContextUDP(ctx, netip.AddrPortFrom(destination, udp.LocalAddr().(*net.UDPAddr).AddrPort().Port()))
	if err != nil {
		t.Fatal("cannot open peer UDP socket")
	}
	defer datagrams.Close()
	if _, err := datagrams.Write([]byte("test")); err != nil {
		t.Fatal("cannot send peer datagram")
	}
	probe, stop := context.WithTimeout(ctx, 500*time.Millisecond)
	defer stop()
	conn, err := peer.DialContextTCP(probe, netip.AddrPortFrom(destination, tcp.Addr().(*net.TCPAddr).AddrPort().Port()))
	if err == nil {
		conn.Close()
		t.Errorf("peer reached unregistered TCP port on %v", destination)
	}
	if ctx.Err() != nil {
		t.Fatal("test deadline expired before finishing probes")
	}
	if err := udp.SetReadDeadline(time.Now().Add(150 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := udp.ReadFromUDP(make([]byte, 16)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("unexpected UDP forwarding to %v or read failure", local)
	}
	if err := tcp.SetDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if conn, err := tcp.Accept(); err == nil {
		conn.Close()
		t.Errorf("unexpected TCP forwarding to %v", local)
	} else if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal(err)
	}
}

// Provide one local relay so the node can enter the running state.
func testRelay(t *testing.T) *tailcfg.DERPMap {
	t.Helper()
	relay := derpserver.New(key.NewNode(), logger.Discard)
	t.Cleanup(func() { relay.Close() })
	server := httptest.NewTLSServer(derpserver.Handler(relay))
	t.Cleanup(server.Close)
	stun, stop := stuntest.ServeWithPacketListener(t, loopbackSTUN{})
	t.Cleanup(stop)
	const address = "127.0.0.1"
	return &tailcfg.DERPMap{Regions: map[tailcfg.DERPRegionID]*tailcfg.DERPRegion{
		1: {RegionID: 1, RegionCode: "local", Nodes: []*tailcfg.DERPNode{{
			Name: "local", RegionID: 1, HostName: address, IPv4: address, IPv6: "none",
			DERPPort: server.Listener.Addr().(*net.TCPAddr).Port, InsecureForTests: true,
			STUNPort: stun.Port, STUNTestIP: address,
		}}},
	}}
}

// The STUN test helper otherwise binds to all network interfaces.
type loopbackSTUN struct{}

func (loopbackSTUN) ListenPacket(ctx context.Context, network, _ string) (net.PacketConn, error) {
	var config net.ListenConfig
	return config.ListenPacket(ctx, network, "127.0.0.1:0")
}
