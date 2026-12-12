package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"time"

	"github.com/grauzone-labs/prompt-jail/internal/gateway/access"
)

// Only the embedded library needs the raw enrollment input.
type enrollmentKey string

func (enrollmentKey) Format(out fmt.State, _ rune) {
	io.WriteString(out, "[redacted]")
}

// Only the inbound listener crosses this boundary. Egress has no tailnet
// dialer, resolver, routing configuration or node management interface.
type tailnetOpener func(ctx context.Context, key enrollmentKey, port uint16) (tailnetEndpoint, error)

type tailnetEndpoint struct {
	listener net.Listener
	node     io.Closer
	address  netip.AddrPort
	name     string
}

func isPipe(input *os.File) bool {
	info, err := input.Stat()
	return err == nil && info.Mode()&os.ModeNamedPipe != 0
}

// readAuthKey runs before the gateway opens any ports. Inherited stdin
// need not support deadlines. On timeout the command exits, even if the
// sender still has the pipe open.
func readAuthKey(input io.Reader) enrollmentKey {
	const limit = 4096
	result := make(chan enrollmentKey, 1)
	go func() {
		data, err := io.ReadAll(io.LimitReader(input, limit+1))
		defer clear(data)
		if err != nil || len(data) > limit {
			result <- ""
			return
		}
		data = bytes.TrimSuffix(data, []byte("\n"))
		for _, ch := range data {
			if ch < 0x21 || ch > 0x7e {
				result <- ""
				return
			}
		}
		result <- enrollmentKey(data)
	}()
	select {
	case key := <-result:
		return key
	case <-time.After(10 * time.Second):
		return ""
	}
}

// A gateway consumes one key and attempts enrollment once. A failed
// enrollment never takes down workstation access, egress or policy reloads.
type tailnetAccess struct {
	join   tailnetOpener
	key    enrollmentKey
	cancel context.CancelFunc
	done   chan struct{}
}

const restartTailscale = "Restart with a fresh auth key to restore Tailscale access."

// The first successful access configuration consumes the only enrollment
// attempt. A later listener failure needs a new key even after SIGHUP.
func (a *tailnetAccess) recovery() string {
	if a == nil {
		return ""
	}
	if a.done == nil {
		return " Tailscale enrollment waits for inbound access. If the key expires, restart with a fresh auth key."
	}
	return " Tailscale access is closed. " + restartTailscale
}

func (a *tailnetAccess) start(server *access.Server, stdout, stderr io.Writer) {
	if a == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.cancel = cancel
	a.done = make(chan struct{})
	key := a.key
	a.key = ""
	go func() {
		defer close(a.done)
		timeout, stop := context.WithTimeout(ctx, time.Minute)
		port := server.Address().Port()
		endpoint, err := a.join(timeout, key, port)
		stop()
		if err == nil {
			defer endpoint.node.Close()
			fmt.Fprintf(stdout, "Listening for tailnet access on %v (%s)\n", endpoint.address, endpoint.name)
			server.ServeTailnet(endpoint.listener)
		}
		// Library errors can contain private login details.
		if ctx.Err() == nil {
			fmt.Fprintln(stderr, "prompt-jail-gateway: Tailscale access is closed. Check /dev/shm, network connectivity and device approval.", restartTailscale)
		}
	}()
}
