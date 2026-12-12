//go:build ts_omit_logtail

package main

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"

	"golang.org/x/sys/unix"
	"tailscale.com/ipn"
	"tailscale.com/ipn/store/mem"
	"tailscale.com/tsnet"
)

type ephemeralNode struct {
	*tsnet.Server
}

func (n ephemeralNode) Close() error {
	return errors.Join(n.Server.Close(), os.RemoveAll(n.Dir))
}

// tsnet still requires a private directory even with a memory store and
// log uploads compiled out. Keep it off persistent storage as well.
func joinTailscale(ctx context.Context, key string, port uint16) (tailnetEndpoint, error) {
	const root = "/dev/shm"
	var fs unix.Statfs_t
	if err := unix.Statfs(root, &fs); err != nil || fs.Type != unix.TMPFS_MAGIC {
		return tailnetEndpoint{}, errors.New("Tailscale needs tmpfs at /dev/shm")
	}
	dir, err := os.MkdirTemp(root, "prompt-jail-")
	if err != nil {
		return tailnetEndpoint{}, err
	}
	node := newTailscaleNode(dir, key)
	status, err := node.Up(ctx)
	if err != nil {
		node.Close()
		return tailnetEndpoint{}, err
	}
	// Listen is private to this node. No Funnel, subnet routes, exit node,
	// kernel interface or fallback forwarding.
	ln, err := node.Listen("tcp", fmt.Sprintf(":%d", port))
	if err != nil {
		node.Close()
		return tailnetEndpoint{}, err
	}
	return tailnetEndpoint{ln, node, netip.AddrPortFrom(status.TailscaleIPs[0], port)}, nil
}

func newTailscaleNode(dir, key string) ephemeralNode {
	return ephemeralNode{&tsnet.Server{
		Dir:        dir,
		Store:      new(mem.Store),
		Ephemeral:  true,
		Hostname:   "prompt-jail-gateway",
		AuthKey:    key,
		ControlURL: ipn.DefaultControlURL,
		UserLogf:   func(string, ...any) {},
		Logf:       func(string, ...any) {},
	}}
}
