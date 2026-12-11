package access

import (
	"errors"
	"net"
	"sync"

	"github.com/grauzone-labs/prompt-jail/internal/gateway/relay"
)

// limitConnections holds a slot until the accepted connection closes, even
// after an HTTP upgrade or CONNECT. The wrapper preserves TCP half-closes.
func limitConnections(listener net.Listener) net.Listener {
	return &limitedListener{
		Listener: listener,
		slots:    make(chan struct{}, maxConnections),
		done:     make(chan struct{}),
	}
}

type limitedListener struct {
	net.Listener
	slots     chan struct{}
	done      chan struct{}
	closeOnce sync.Once
}

func (l *limitedListener) Accept() (net.Conn, error) {
	select {
	case l.slots <- struct{}{}:
	case <-l.done:
		return nil, net.ErrClosed
	}
	conn, err := l.Listener.Accept()
	if err != nil {
		<-l.slots
		return nil, err
	}
	return &limitedConn{Conn: conn, slots: l.slots}, nil
}

func (l *limitedListener) Close() error {
	l.closeOnce.Do(func() { close(l.done) })
	return l.Listener.Close()
}

type limitedConn struct {
	net.Conn
	slots     chan struct{}
	closeOnce sync.Once
}

func (c *limitedConn) Close() error {
	err := c.Conn.Close()
	c.closeOnce.Do(func() { <-c.slots })
	return err
}

func (c *limitedConn) CloseWrite() error {
	if conn, ok := c.Conn.(relay.HalfCloser); ok {
		return conn.CloseWrite()
	}
	return errors.ErrUnsupported
}
