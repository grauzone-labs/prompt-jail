package access

import (
	"bufio"
	"context"
	"net"
	"net/http"

	"github.com/grauzone-labs/prompt-jail/internal/gateway/relay"
)

// This authority selects the configured user-facing SSH service. It never
// determines where the gateway dials.
const userFacingSSHAuthority = "prompt-jail-ssh:22"

// serveUserFacingSSH hands off an authorized CONNECT and relays the bytes
// to the user-facing SSH port fixed at startup.
func (s *Server) serveUserFacingSSH(w http.ResponseWriter, r *http.Request) {
	upstream, err := s.dialAgentPort(r.Context(), s.endpoints.UserFacingSSHPort)
	if err != nil {
		accessError(w, "The gateway could not reach user-facing SSH in the agent container.", http.StatusBadGateway)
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

// bufferedConn reads bytes already buffered by HTTP before pulling more
// from the underlying connection.
type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c bufferedConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

func (c bufferedConn) CloseWrite() error {
	return relay.CloseWrite(c.Conn)
}
