//go:build ts_omit_logtail && ts_omit_portmapper

package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strings"

	"golang.org/x/sys/unix"
	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/ipn/store/mem"
	"tailscale.com/tsnet"
)

type privateNode interface {
	Up(context.Context) (*ipnstate.Status, error)
	Listen(network, address string) (net.Listener, error)
	Close() error
}

type ephemeralNode struct {
	privateNode
	dir string
}

func (n ephemeralNode) Close() error {
	return errors.Join(n.privateNode.Close(), os.RemoveAll(n.dir))
}

func joinTailscale(ctx context.Context, key tailscaleAuthKey, port uint16) (tailnetEndpoint, error) {
	return enroll(ctx, port, "/dev/shm", func(dir, name string) privateNode {
		return newTailscaleNode(dir, name, string(key))
	})
}

// tsnet still requires a private directory even with a memory store and
// log uploads compiled out. Keep it off persistent storage as well.
func enroll(ctx context.Context, port uint16, root string, configure func(dir, name string) privateNode) (tailnetEndpoint, error) {
	var fs unix.Statfs_t
	if err := unix.Statfs(root, &fs); err != nil || fs.Type != unix.TMPFS_MAGIC {
		return tailnetEndpoint{}, errTailscaleStorage
	}
	dir, err := os.MkdirTemp(root, "prompt-jail-")
	if err != nil {
		return tailnetEndpoint{}, errTailscaleStorage
	}
	name := "prompt-jail-" + strings.ToLower(rand.Text()[:12])
	node := ephemeralNode{configure(dir, name), dir}
	status, err := node.Up(ctx)
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		node.Close()
		return tailnetEndpoint{}, err
	}
	// Listen is private to this node. No Funnel, subnet routes, exit node,
	// kernel interface or fallback forwarding.
	ln, err := node.Listen("tcp", fmt.Sprintf(":%d", port))
	if err != nil {
		node.Close()
		return tailnetEndpoint{}, errTailscaleListen
	}
	return tailnetEndpoint{listener: ln, node: node, name: name, address: netip.AddrPortFrom(status.TailscaleIPs[0], port)}, nil
}

func newTailscaleNode(dir, name, key string) *tsnet.Server {
	return &tsnet.Server{
		Dir:        dir,
		Store:      new(mem.Store),
		Ephemeral:  true,
		Hostname:   name,
		AuthKey:    key,
		ControlURL: ipn.DefaultControlURL,
		UserLogf:   func(string, ...any) {},
		Logf:       func(string, ...any) {},
	}
}
