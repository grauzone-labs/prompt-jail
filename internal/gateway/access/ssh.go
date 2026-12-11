package access

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"

	"github.com/grauzone-labs/prompt-jail/internal/gateway/relay"
)

// This authority selects the configured user-facing SSH service. It never
// determines where the gateway dials.
const userFacingSSHAuthority = "prompt-jail-ssh:22"

func (s *Server) serveUserFacingSSH(w http.ResponseWriter, r *http.Request) {
	target := netip.AddrPortFrom(s.agentContainer, s.userFacingSSHPort)
	upstream, err := s.dialAgentContainer(r.Context(), target)
	if err != nil {
		http.Error(w, "The gateway could not reach user-facing SSH in the agent container.", http.StatusBadGateway)
		return
	}
	defer upstream.Close()
	stop := context.AfterFunc(r.Context(), func() { upstream.Close() })
	defer stop()

	conn, stream, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	if _, err := stream.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	if err := stream.Flush(); err != nil {
		return
	}

	// HTTP may have read the client's SSH identification along with CONNECT.
	client := bufferedConn{Conn: conn, reader: stream.Reader}
	done := make(chan struct{})
	go func() {
		defer close(done)
		relay.CopyDirection(upstream, client)
	}()
	relay.CopyDirection(client, upstream)
	<-done
}

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c bufferedConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

func (c bufferedConn) CloseWrite() error {
	if conn, ok := c.Conn.(relay.HalfCloser); ok {
		return conn.CloseWrite()
	}
	return errors.ErrUnsupported
}
