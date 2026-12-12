//go:build ts_omit_logtail && ts_omit_portmapper

package main

import (
	"context"
	"crypto/rand"
	"net"
	"net/http/httptest"
	"net/netip"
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
