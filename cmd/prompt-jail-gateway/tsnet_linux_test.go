//go:build ts_omit_logtail && ts_omit_portmapper

package main

import (
	"context"
	"crypto/rand"
	"errors"
	"net"
	"net/netip"
	"os"
	"testing"

	"tailscale.com/feature/buildfeatures"
	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/ipn/store/mem"
)

// Inspect the options passed to tsnet without starting a real node.
// On upgrades check tsnet's unmatched TCP and UDP handlers and the
// inbound packet filter too. See ADR 0004, "Upgrading tsnet".
func TestTailscaleNodeIsPrivateAndEphemeral(t *testing.T) {
	key := rand.Text()
	node := newTailscaleNode(t.TempDir(), "demo", key)
	if _, ok := node.Store.(*mem.Store); !ok || !node.Ephemeral || node.AuthKey != key {
		t.Error("node must use the supplied key and an ephemeral memory store")
	}
	if node.Hostname != "demo" {
		t.Error("gateway needs a distinct device name")
	}
	if buildfeatures.HasPortMapper {
		t.Error("automatic router port mapping must be disabled")
	}
	if node.ControlURL != ipn.DefaultControlURL || node.Tun != nil || node.RunWebClient {
		t.Error("unexpected control server, network interface or management listener")
	}
	if buildfeatures.HasLogTail || node.UserLogf == nil || node.Logf == nil {
		t.Error("node logging must be disabled")
	}
}

type fakeNode struct {
	failUp, failListen bool
	closed             bool
	network, address   string
}

func (n *fakeNode) Up(context.Context) (*ipnstate.Status, error) {
	if n.failUp {
		return nil, errors.New("enrollment failed")
	}
	return &ipnstate.Status{TailscaleIPs: []netip.Addr{netip.MustParseAddr("fd7a:115c:a1e0::1")}}, nil
}

func (n *fakeNode) Listen(network, address string) (net.Listener, error) {
	n.network, n.address = network, address
	if n.failListen {
		return nil, errors.New("private listener failed")
	}
	return net.Listen("tcp4", "127.0.0.1:0")
}

func (n *fakeNode) Close() error { n.closed = true; return nil }

func TestTailnetEnrollmentAndCleanup(t *testing.T) {
	if _, err := enroll(t.Context(), 7000, "/proc", func(string, string) privateNode {
		t.Fatal("accepted non-tmpfs working directory")
		return nil
	}); !errors.Is(err, errTailscaleStorage) {
		t.Fatal("expected tmpfs error")
	}
	var previous string
	for _, node := range []*fakeNode{{}, {failUp: true}, {failListen: true}} {
		var dir string
		endpoint, err := enroll(t.Context(), 7000, "/dev/shm", func(path, name string) privateNode {
			dir = path
			if name == "" || name == previous {
				t.Error("expected a fresh node name")
			}
			previous = name
			if info, err := os.Stat(path); err != nil || info.Mode().Perm()&0o077 != 0 {
				t.Error("expected a private directory")
			}
			return node
		})
		if err == nil {
			endpoint.listener.Close()
			endpoint.node.Close()
			if node.network != "tcp" || node.address != ":7000" || endpoint.address.String() != "[fd7a:115c:a1e0::1]:7000" || endpoint.name != previous {
				t.Error("wrong private listener or announcement")
			}
		}
		if node.failListen && !errors.Is(err, errTailscaleListen) {
			t.Error("missing listener failure diagnostic")
		}
		if (node.failUp || node.failListen) != (err != nil) {
			t.Fatalf("failUp=%t failListen=%t, got %v", node.failUp, node.failListen, err)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) || !node.closed {
			t.Error("node or working directory left behind")
		}
	}
}
