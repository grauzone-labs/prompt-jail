package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"time"
)

// Only the embedded library needs the raw Tailscale auth key.
type tailscaleAuthKey string

func (tailscaleAuthKey) Format(out fmt.State, _ rune) {
	io.WriteString(out, "[redacted]")
}

// Only the tailnet listener crosses this boundary. Egress has no tailnet
// dialer, resolver, routing configuration or node management interface.
type tailnetOpener func(ctx context.Context, key tailscaleAuthKey, port uint16) (tailnetEndpoint, error)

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

// readTailscaleAuthKey runs before the gateway opens any ports. Inherited stdin
// need not support deadlines. On timeout the command exits, even if the
// sender still has the pipe open.
func readTailscaleAuthKey(input io.Reader) tailscaleAuthKey {
	const limit = 4096
	result := make(chan tailscaleAuthKey, 1)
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
		result <- tailscaleAuthKey(data)
	}()
	select {
	case key := <-result:
		return key
	case <-time.After(10 * time.Second):
		return ""
	}
}

// A gateway consumes one key and attempts enrollment once. A failed
// enrollment never takes down the workstation listener, egress or policy reloads.
type tailscaleAccess struct {
	join   tailnetOpener
	key    tailscaleAuthKey
	cancel context.CancelFunc
	done   chan struct{}
}

const restartTailscale = "Restart with a fresh Tailscale auth key to restore Tailscale access."

var (
	errTailscaleStorage = errors.New("Tailscale working directory unavailable")
	errTailscaleListen  = errors.New("tailnet listener unavailable")
)

// Use only fixed messages. Library errors can contain private login details.
// A nil error means enrollment succeeded but the listener then stopped.
func tailscaleFailure(err error) string {
	switch {
	case err == nil:
		return "The tailnet listener stopped."
	case errors.Is(err, errTailscaleStorage):
		return "Check that /dev/shm is writable and mounted as tmpfs."
	case errors.Is(err, errTailscaleListen):
		return "The tailnet listener could not open the configured access port."
	case errors.Is(err, context.DeadlineExceeded):
		return "Tailscale enrollment timed out. Check device approval and network connectivity."
	default:
		return "Tailscale enrollment failed. Check the Tailscale auth key and network connectivity."
	}
}

// The first successful access configuration consumes the only enrollment
// attempt. A later listener failure needs a new key even after SIGHUP.
func (a *tailscaleAccess) recovery() string {
	if a == nil {
		return ""
	}
	if a.key != "" {
		return " Tailscale enrollment waits for inbound access. If the key expires, restart with a fresh Tailscale auth key."
	}
	return " " + restartTailscale
}

// The event loop closes published only after the entire line reaches stdout.
type tailscaleAnnouncement struct {
	line      string
	published chan struct{}
}

// Shutdown can win before the event loop takes the line or after a
// failed write. Neither path may accept connections.
func (e tailnetEndpoint) awaitAnnouncement(ctx context.Context, ready chan<- tailscaleAnnouncement) bool {
	announcement := tailscaleAnnouncement{
		line:      fmt.Sprintf("Listening for Tailscale access on %v (%s)", e.address, e.name),
		published: make(chan struct{}),
	}
	select {
	case ready <- announcement:
	case <-ctx.Done():
		return false
	}
	select {
	case <-announcement.published:
		return true
	case <-ctx.Done():
		return false
	}
}

func (a *tailscaleAccess) start(server accessListener, stderr io.Writer) <-chan tailscaleAnnouncement {
	if a == nil || a.key == "" {
		return nil
	}
	ready := make(chan tailscaleAnnouncement)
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
			if !endpoint.awaitAnnouncement(ctx, ready) {
				endpoint.listener.Close()
				return
			}
			server.ServePrivateListener(endpoint.listener)
		}
		if ctx.Err() == nil {
			fmt.Fprintln(stderr, "prompt-jail-gateway: Tailscale access is closed.", tailscaleFailure(err), restartTailscale)
		}
	}()
	return ready
}

// stop cancels the sole attempt without waiting for node cleanup.
// Remember the attempt for reload diagnostics after the workstation listener stops.
func (a *tailscaleAccess) stop() {
	if a == nil || a.cancel == nil {
		return
	}
	a.cancel()
	a.cancel = nil
}

// Give tsnet its five-second shutdown window plus a margin. An unresponsive
// library must not hold up the gateway after the access server has closed.
func (a *tailscaleAccess) waitForCleanup() {
	if a == nil || a.done == nil {
		return
	}
	select {
	case <-a.done:
	case <-time.After(6 * time.Second):
	}
}
