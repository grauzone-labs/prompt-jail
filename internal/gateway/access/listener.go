package access

import (
	"net"
	"net/netip"
	"sync"

	"github.com/grauzone-labs/prompt-jail/internal/gateway/relay"
)

// limitConnections holds a slot until the accepted connection closes, even
// after an HTTP upgrade or CONNECT. The wrapper preserves TCP half-closes.
func limitConnections(listener net.Listener, agentContainer netip.Addr) *limitedListener {
	return &limitedListener{
		Listener:       listener,
		agentContainer: agentContainer,
		slots:          make(chan struct{}, maxConnections),
		done:           make(chan struct{}),
	}
}

type limitedListener struct {
	net.Listener
	agentContainer netip.Addr
	tailnet        bool
	slots          chan struct{}
	done           chan struct{}
	closeOnce      sync.Once
}

func (l *limitedListener) Accept() (net.Conn, error) {
	select {
	case l.slots <- struct{}{}:
	case <-l.done:
		return nil, net.ErrClosed
	}
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			<-l.slots
			return nil, err
		}
		if peer, ok := conn.RemoteAddr().(*net.TCPAddr); ok && peer.AddrPort().Addr().Unmap() == l.agentContainer {
			conn.Close()
			continue
		}
		return &limitedConn{Conn: conn, slots: l.slots, tailnet: l.tailnet}, nil
	}
}

func (l *limitedListener) Close() error {
	l.closeOnce.Do(func() { close(l.done) })
	return l.Listener.Close()
}

type limitedConn struct {
	net.Conn
	tailnet   bool
	slots     chan struct{}
	closeOnce sync.Once
}

func (c *limitedConn) Close() error {
	err := c.Conn.Close()
	c.closeOnce.Do(func() { <-c.slots })
	return err
}

func (c *limitedConn) CloseWrite() error {
	return relay.CloseWrite(c.Conn)
}
