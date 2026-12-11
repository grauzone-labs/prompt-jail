package gateway

import (
	"errors"
	"fmt"
	"io"
	"net"
	"time"
)

// A protocol is one of the two kinds of connection the gateway forwards. In
// both, the client names the host it wants in the first bytes it sends.
type protocol struct {
	service Service
	// port is the port of the named host to which the connection goes.
	port uint16
	// readBeginning reads the beginning of a connection, as far as it must
	// to know which host the client names. It supplies a refusal writer even
	// when it returns a *malformed error for a beginning it cannot forward.
	readBeginning func(r io.Reader) (connectionBeginning, error)
}

// connectionBeginning holds the host exactly as the client named it and
// the bytes already read from the connection, plus how to write a refusal.
// On a parse error only the refusal writer is needed.
type connectionBeginning struct {
	host   string
	read   []byte
	refuse refusalWriter
}

// A refusalWriter answers in the client's protocol and reports whether it
// wrote a response.
type refusalWriter func(w io.Writer, r refusal) (wrote bool)

// A refusal says why the gateway does not forward a connection.
type refusal struct {
	reason reason
	// detail is the explanation in words for the client.
	detail string
}

// A reason is a kind of refusal.
type reason int

const (
	// notUnderstood: the beginning is malformed, names no host or uses a
	// protocol feature the gateway refuses.
	notUnderstood reason = iota
	// notAllowed: the network mode does not permit the host on this listener.
	notAllowed
	// notReached: the named host is allowed, and the gateway could not open
	// a connection to it.
	notReached
)

// malformed is the beginning of a connection that the gateway does not
// forward, whatever the allow-list holds. Its text says what is wrong, as
// the end of a sentence that begins with "the request" or "the handshake".
// An HTTP client is sent that sentence. A TLS client is sent nothing, so the
// texts for handshakes are read only in this code, until the gateway keeps
// a record of what it refused.
type malformed struct{ problem string }

func (m *malformed) Error() string { return m.problem }

// forward accepts the connections of one protocol and forwards each to the
// host it names, if the network mode permits it.
func (g *Gateway) forward(listener *net.TCPListener, p *protocol) {
	g.accept(listener, p.service, func(conn net.Conn) { g.forwardConnection(conn, p) })
}

// forwardConnection handles one connection from the agent container.
//
// The gateway decides by the host that the client's first message names,
// and from then on passes bytes on unchanged in both directions. Whatever
// follows on the same connection goes to the same host; the gateway does
// not look at it.
func (g *Gateway) forwardConnection(conn net.Conn, p *protocol) {
	// The time the client has to name its host. It is counted from here and
	// does not grow with every byte that arrives.
	if err := conn.SetReadDeadline(time.Now().Add(g.limits.naming)); err != nil {
		return
	}
	beginning, err := p.readBeginning(conn)
	if err != nil {
		var problem *malformed
		if errors.As(err, &problem) {
			g.refuse(conn, beginning.refuse, refusal{reason: notUnderstood, detail: problem.Error()})
		}
		// Any other error is a client that hung up or took too long.
		return
	}
	host, allowed := g.namedHost(beginning.host)
	if !allowed {
		r := refusal{reason: notAllowed}
		switch {
		case g.mode == ModeNone:
			r.detail = "the network mode of this sandbox is none"
		case isWorkstationName(host):
			r.detail = fmt.Sprintf("the name %q is reserved for dedicated workstation service ports", host)
		case g.mode == ModeFull:
			r.detail = fmt.Sprintf("the request does not name a valid host: %q", beginning.host)
		default:
			r.detail = fmt.Sprintf("the host %q is not on the allow-list of this sandbox", beginning.host)
		}
		g.refuse(conn, beginning.refuse, r)
		return
	}

	if !g.auditEgress(host) {
		return
	}
	there, err := g.reachHost(host, p.port, g.needsPublicAddress(host))
	if err != nil {
		detail := fmt.Sprintf("the gateway could not reach the host %q: %s", host, err)
		if g.mode != ModeFull {
			detail = fmt.Sprintf("the host %q is on the allow-list of this sandbox, but the gateway could not reach it: %s", host, err)
		}
		g.refuse(conn, beginning.refuse, refusal{reason: notReached, detail: detail})
		return
	}
	tracked := g.track(there)
	if tracked == nil {
		return
	}
	defer g.release(tracked)

	// Hand on what the client sent so far, in the time that reaching the
	// host may take.
	if err := there.SetWriteDeadline(time.Now().Add(g.limits.dial)); err != nil {
		return
	}
	if _, err := there.Write(beginning.read); err != nil {
		return
	}
	// From here on the connection may stay open and idle for as long as the
	// two ends keep it: a program may hold a connection to its provider open
	// for hours. A sandbox can fill its own gateway that way, up to
	// limits.connections, and no other.
	if there.SetWriteDeadline(time.Time{}) != nil || conn.SetReadDeadline(time.Time{}) != nil {
		return
	}
	g.relay(conn, there)
}

// refuse answers a client whose connection the gateway does not forward,
// and gives it a limited time to take the answer.
func (g *Gateway) refuse(conn net.Conn, write refusalWriter, r refusal) {
	// Counted from now: reaching a host may have taken a while.
	if conn.SetWriteDeadline(time.Now().Add(g.limits.naming)) != nil {
		return
	}
	if !write(conn, r) {
		return
	}
	// Closing a connection on which unread bytes wait makes the system
	// reset it, and the reset can overtake the answer. So say that the
	// gateway is done sending, and take what the client still sends for a
	// moment.
	sending, ok := conn.(halfCloser)
	if !ok || sending.CloseWrite() != nil || conn.SetReadDeadline(time.Now().Add(g.limits.farewell)) != nil {
		return
	}
	_, _ = io.CopyN(io.Discard, conn, maxFarewell)
}

// A halfCloser is a connection on which one side can say that it has
// finished sending while it goes on receiving, as a TCP connection can.
type halfCloser interface{ CloseWrite() error }

// maxFarewell is how many bytes the gateway takes from a client it has
// refused, so that its answer arrives.
const maxFarewell = 65536

// relay passes bytes between two connections until both directions have
// ended. It does not look at them.
func (g *Gateway) relay(a, b net.Conn) {
	done := make(chan struct{})
	g.run(func() {
		defer close(done)
		pass(a, b)
	})
	pass(b, a)
	<-done
}

// pass copies what from sends to to. When from has finished sending, it
// tells to so and leaves the other direction open: a program may send its
// request, say that it is done, and then read the reply. After any other end
// it closes both connections, which also ends the other direction.
func pass(to, from net.Conn) {
	_, err := io.Copy(to, from)
	if sending, ok := to.(halfCloser); ok && err == nil {
		if sending.CloseWrite() == nil {
			return
		}
	}
	to.Close()
	from.Close()
}

// accept takes connections from listener and runs handle for each. A service
// handles a limited number of connections at a time, over all the addresses
// it listens on. A connection beyond that number waits for a place: one per
// address in the hands of accept, the rest in the system's queue. accept
// closes a connection when handle returns.
func (g *Gateway) accept(listener *net.TCPListener, service Service, handle func(net.Conn)) {
	places := g.places[service]
	for {
		conn, err := listener.Accept()
		if err != nil {
			// Stop if the gateway closed the listener. Other errors, such
			// as too many open files, may resolve before the next attempt.
			if !g.pause() {
				return
			}
			continue
		}
		tracked := g.track(conn)
		if tracked == nil {
			return
		}
		// Take the place after the connection, not before: a loop that
		// waits for a connection must not hold a place that a connection on
		// another address could use.
		select {
		case places <- struct{}{}:
		case <-g.ctx.Done():
			g.release(tracked)
			return
		}
		g.run(func() {
			defer func() { <-places }()
			defer g.release(tracked)
			handle(conn)
		})
	}
}

// pause waits a moment before a loop tries again what just failed, so that
// an error that stays does not keep a processor busy. It reports false when
// the gateway was closed meanwhile.
func (g *Gateway) pause() bool {
	select {
	case <-g.ctx.Done():
		return false
	case <-time.After(50 * time.Millisecond):
		return true
	}
}
