//go:build ts_omit_logtail

package main

import (
	"crypto/rand"
	"testing"

	"tailscale.com/feature/buildfeatures"
	"tailscale.com/ipn"
	"tailscale.com/ipn/store/mem"
)

// Inspect the options passed to tsnet without starting a real node.
func TestTailscaleNodeIsPrivateAndEphemeral(t *testing.T) {
	key := rand.Text()
	node := newTailscaleNode(t.TempDir(), key)
	if _, ok := node.Store.(*mem.Store); !ok || !node.Ephemeral || node.AuthKey != key {
		t.Error("node must use the supplied key and an ephemeral memory store")
	}
	if node.ControlURL != ipn.DefaultControlURL || node.Tun != nil || node.RunWebClient {
		t.Error("unexpected control server, network interface or management listener")
	}
	if buildfeatures.HasLogTail || node.UserLogf == nil || node.Logf == nil {
		t.Error("node logging must be disabled")
	}
}
