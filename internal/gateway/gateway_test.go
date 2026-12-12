package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

// The tests in this package start a real gateway on the loopback address, on
// ports the system chooses, and reach it the way an agent container does:
// with DNS queries, TLS handshakes and HTTP requests over real sockets.
// The fake outside records calls to Resolve and Connect and directs them
// to loopback servers. The default resolver test runs its own DNS server on
// loopback, and the default connector test uses a loopback listener.

// loopback is the address the gateway of a test listens on.
var loopback = netip.MustParseAddr("127.0.0.1")

// requireLoopbackAddress skips when the system cannot bind the loopback
// address. A later gateway startup failure still fails the test.
func requireLoopbackAddress(t *testing.T, address netip.Addr) {
	t.Helper()
	listener, err := net.ListenTCP("tcp", net.TCPAddrFromAddrPort(netip.AddrPortFrom(address, 0)))
	if errors.Is(err, syscall.EADDRNOTAVAIL) || errors.Is(err, syscall.EAFNOSUPPORT) ||
		errors.Is(err, syscall.EPROTONOSUPPORT) {
		t.Skipf("loopback address %v is unavailable: %v", address, err)
	}
	if err != nil {
		t.Fatal(err)
	}
	listener.Close()
}

// patience is how long a test waits for something that should happen.
const patience = 5 * time.Second

// outside stands for everything beyond the gateway: the resolver it asks for
// the addresses of hosts, and the network on which it connects to them. It
// knows the fake hosts of a test under addresses that look like addresses
// outside, and leads a connection to such an address to the local server
// that plays the host.
type outside struct {
	mu sync.Mutex
	// names maps a complete host name, such as "allowed.example.", to the
	// addresses the resolver gives for it.
	names map[string][]netip.Addr
	// servers maps an address and port to the address of a local server.
	servers map[netip.AddrPort]string
	// asked lists everything the gateway asked of the outside, in order:
	// "lookup allowed.example." and "connect 203.0.113.1:443".
	asked []string
}

// host makes the local server at address reachable under a host name and
// port, and returns the address that the name resolves to: one from a range
// reserved for examples, so that it looks like an address outside.
func (o *outside) host(name string, port uint16, address string) netip.Addr {
	o.mu.Lock()
	defer o.mu.Unlock()
	known := o.names[name+"."]
	if len(known) == 0 {
		known = []netip.Addr{netip.AddrFrom4([4]byte{203, 0, 113, byte(len(o.names) + 1)})}
	}
	o.setLocked(name, known...)
	o.serveLocked(netip.AddrPortFrom(known[0], port), address)
	return known[0]
}

// resolvesTo makes a host name resolve to the given addresses.
func (o *outside) resolvesTo(name string, addresses ...string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	var parsed []netip.Addr
	for _, address := range addresses {
		parsed = append(parsed, netip.MustParseAddr(address))
	}
	o.setLocked(name, parsed...)
}

// serve leads a connection to an address and port to the local server at
// address.
func (o *outside) serve(to string, address string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.serveLocked(netip.MustParseAddrPort(to), address)
}

func (o *outside) setLocked(name string, addresses ...netip.Addr) {
	if o.names == nil {
		o.names = make(map[string][]netip.Addr)
	}
	o.names[name+"."] = addresses
}

func (o *outside) serveLocked(to netip.AddrPort, address string) {
	if o.servers == nil {
		o.servers = make(map[netip.AddrPort]string)
	}
	o.servers[to] = address
}

// resolve is the Resolve function of the gateway under test.
func (o *outside) resolve(_ context.Context, name string) ([]netip.Addr, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.asked = append(o.asked, "lookup "+name)
	addresses, known := o.names[name]
	if !known {
		return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
	}
	return addresses, nil
}

// connect is the Connect function of the gateway under test.
func (o *outside) connect(ctx context.Context, to netip.AddrPort) (net.Conn, error) {
	o.mu.Lock()
	o.asked = append(o.asked, "connect "+to.String())
	server, known := o.servers[to]
	o.mu.Unlock()
	if !known {
		return nil, fmt.Errorf("connect to %v: connection refused", to)
	}
	var dialer net.Dialer
	return dialer.DialContext(ctx, "tcp", server)
}

// reached returns everything the gateway asked of the outside so far.
func (o *outside) reached() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.asked)
}

// expectReached fails the test unless the gateway asked exactly this of the
// outside.
func (o *outside) expectReached(t *testing.T, want ...string) {
	t.Helper()
	if got := o.reached(); !slices.Equal(got, want) {
		t.Errorf("the gateway asked the outside for %q, want %q", got, want)
	}
}

// expectUntouched fails the test if the gateway looked up or contacted
// anything outside.
func (o *outside) expectUntouched(t *testing.T) {
	t.Helper()
	if reached := o.reached(); len(reached) != 0 {
		t.Errorf("the gateway asked the outside for %q, want nothing to leave it", reached)
	}
}

// startGateway starts a gateway on the loopback address that allows the
// given host names and reaches out through o. The test closes it.
func startGateway(t *testing.T, o *outside, allowed ...string) *Gateway {
	t.Helper()
	return startLimitedGateway(t, o, defaultLimits, allowed...)
}

// startLimitedGateway is startGateway with limits of the test's choice.
func startLimitedGateway(t *testing.T, o *outside, limits limits, allowed ...string) *Gateway {
	t.Helper()
	g, err := start(Config{AllowList: allowList(t, allowed...), Addresses: []netip.Addr{loopback}, Resolve: o.resolve, Connect: o.connect}, limits)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Close)
	return g
}

// allowList returns the allow-list that holds the given host names.
func allowList(t *testing.T, allowed ...string) *AllowList {
	t.Helper()
	list, err := ParseAllowList(strings.NewReader(strings.Join(allowed, "\n")))
	if err != nil {
		t.Fatalf("allow-list %q: %v", allowed, err)
	}
	return list
}

// impatient are limits under which the gateway gives up quickly.
var impatient = limits{naming: 150 * time.Millisecond, dial: 150 * time.Millisecond, farewell: 50 * time.Millisecond, connections: 4, dnsConnections: 4}

// promptly is the time within which the gateway does something it does at
// once, such as refusing a beginning it cannot read. A gateway that waited
// for the client instead would take the whole time it gives a client by
// default, twice as long; and the gateway has ample time to act at once,
// also on a machine that is busy with other work.
var promptly = defaultLimits.naming / 2

// endpoint returns the address on which g offers service.
func endpoint(t *testing.T, g *Gateway, service Service) string {
	t.Helper()
	for _, e := range g.Endpoints() {
		if e.Service == service {
			return e.Address.String()
		}
	}
	t.Fatalf("the gateway offers no %s service: %v", service, g.Endpoints())
	return ""
}

// connect opens a TCP connection to a service of g. The test closes it.
func connect(t *testing.T, g *Gateway, service Service) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", endpoint(t, g, service), patience)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(patience)); err != nil {
		t.Fatal(err)
	}
	return conn
}

func TestGatewayListensOnEveryAddressForEveryService(t *testing.T) {
	g := startGateway(t, &outside{})

	var services []string
	for _, e := range g.Endpoints() {
		if e.Address.Addr() != loopback || e.Address.Port() == 0 {
			t.Errorf("%s endpoint is %v, want a port on %v", e.Service, e.Address, loopback)
		}
		services = append(services, string(e.Service))
	}
	if want := []string{"DNS", "TLS", "HTTP"}; !slices.Equal(services, want) {
		t.Errorf("services = %q, want %q", services, want)
	}
}

func TestGatewayWithoutAnAddressDoesNotStart(t *testing.T) {
	g, err := Start(Config{})

	if err == nil {
		g.Close()
		t.Fatal("Start without an address succeeded, want an error")
	}
}

func TestGatewayRefusesAnIPv6ListenAddressWithAZone(t *testing.T) {
	g, err := Start(Config{Addresses: []netip.Addr{netip.MustParseAddr("::1%lo")}})
	if err == nil {
		g.Close()
		t.Fatal("Start with a zoned IPv6 address succeeded")
	}
	if want := `the gateway cannot listen on "::1%lo": use an address without an IPv6 zone, because DNS answers carry only the address`; err.Error() != want {
		t.Errorf("Start error = %q, want %q", err, want)
	}
}

func TestGatewayRefusesTheSameListenAddressInIPv4AndMappedForm(t *testing.T) {
	g, err := Start(Config{Addresses: []netip.Addr{loopback, netip.MustParseAddr("::ffff:127.0.0.1")}})
	if err == nil {
		g.Close()
		t.Fatal("Start accepted two forms of the same address")
	}
	if want := "the gateway is given the address 127.0.0.1 twice"; err.Error() != want {
		t.Errorf("Start error = %q, want %q", err, want)
	}
}

func TestGatewayReportsAPortItCannotOpen(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	port := taken.Addr().(*net.TCPAddr).AddrPort().Port()

	g, err := Start(Config{Addresses: []netip.Addr{loopback}, Ports: Ports{HTTP: port}})

	if err == nil {
		g.Close()
		t.Fatal("Start on a taken port succeeded, want an error")
	}
	var failed *ListenError
	if !errors.As(err, &failed) || failed.Service != ServiceHTTP || failed.Address != netip.AddrPortFrom(loopback, port) {
		t.Fatalf("error = %#v, want a ListenError for HTTP on 127.0.0.1:%d", err, port)
	}
	if runtime.GOOS == "linux" {
		if want := fmt.Sprintf("cannot listen for HTTP on 127.0.0.1:%d: address already in use", port); err.Error() != want || !errors.Is(err, syscall.EADDRINUSE) {
			t.Errorf("error = %q, want %q with the cause of the system", err, want)
		}
	}
}

// A failure on a later address leaves every serve loop unstarted.
func TestGatewayStartsServingAfterEveryAddressBinds(t *testing.T) {
	for _, bindErr := range []error{nil, errors.New("second address could not bind")} {
		name := "both addresses bind"
		if bindErr != nil {
			name = "second address fails"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				second := netip.MustParseAddr("127.0.0.2")
				g := &Gateway{addresses: []netip.Addr{loopback, second}}
				started := make(chan struct{}, len(g.addresses))
				err := g.bindAndServe(Ports{}, func(address netip.Addr, _ Ports) ([]func(), error) {
					if address == second {
						// Let any serve loop started by the first bind run.
						synctest.Wait()
						if len(started) != 0 {
							t.Error("the gateway started serving before the second address bound")
						}
						if bindErr != nil {
							return nil, bindErr
						}
					}
					return []func(){func() { started <- struct{}{} }}, nil
				})
				g.running.Wait()
				if err != bindErr {
					t.Errorf("startup error = %v, want %v", err, bindErr)
				}
				wantStarted := 0
				if bindErr == nil {
					wantStarted = len(g.addresses)
				}
				if got := len(started); got != wantStarted {
					t.Errorf("%d serve loops started, want %d", got, wantStarted)
				}
			})
		})
	}
}

type closeWithStatus func()

func (closeConnection closeWithStatus) Close() error {
	closeConnection()
	return nil
}

func TestShutdownAllowsConnectionsToReadGatewayStatusWhenClosed(t *testing.T) {
	for _, timing := range []string{"tracked before shutdown", "arrives after shutdown"} {
		t.Run(timing, func(t *testing.T) {
			g, err := Start(Config{Addresses: []netip.Addr{loopback}})
			if err != nil {
				t.Fatal(err)
			}
			conn := closeWithStatus(func() { _ = g.Err() })
			done := make(chan struct{})
			go func() {
				defer close(done)
				if timing == "tracked before shutdown" {
					g.track(conn)
					g.Close()
				} else {
					g.Close()
					g.track(conn)
				}
			}()
			select {
			case <-done:
			case <-time.After(patience):
				t.Fatal("reading gateway status while closing a connection blocked shutdown")
			}
		})
	}
}

// The connector may return a net.Conn whose value cannot be a map key.
type connWithNotes struct {
	*net.TCPConn
	notes []string
}

func TestGatewayRelaysOverANonComparableConnection(t *testing.T) {
	world := &outside{}
	host := startRawHost(t)
	world.host("allowed.example", httpPort, host.address)
	g, err := Start(Config{
		AllowList: allowList(t, "allowed.example"),
		Addresses: []netip.Addr{loopback},
		Resolve:   world.resolve,
		Connect: func(ctx context.Context, to netip.AddrPort) (net.Conn, error) {
			conn, err := world.connect(ctx, to)
			if err != nil {
				return nil, err
			}
			return connWithNotes{TCPConn: conn.(*net.TCPConn), notes: []string{"fake host"}}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { g.Close() })
	conn := connect(t, g, ServiceHTTP)
	sent := "GET / HTTP/1.1\r\nHost: allowed.example\r\n\r\n"
	if _, err := io.WriteString(conn, sent); err != nil {
		t.Fatal(err)
	}
	finishSending(t, conn)

	if reply := readAll(t, conn); reply != rawReply {
		t.Fatalf("reply = %q, want %q", reply, rawReply)
	}
	if err := g.Err(); err != nil {
		t.Fatalf("forwarding stopped the gateway: %v", err)
	}
	if got := string(host.next(t)); got != sent {
		t.Errorf("forwarded %q, want %q", got, sent)
	}
}

// rawHost is a fake host outside the sandbox that speaks no protocol: it
// reads what arrives until the other side has finished sending, hands that
// to the test, answers with the reply and closes.
type rawHost struct {
	address  string
	received chan []byte
	// arrived gets a value for every connection that reaches the host.
	arrived chan struct{}
}

const rawReply = "the host has read everything"

func startRawHost(t *testing.T) *rawHost {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	host := &rawHost{address: listener.Addr().String(), received: make(chan []byte, 16), arrived: make(chan struct{}, 16)}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			host.arrived <- struct{}{}
			go func() {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(patience))
				all, _ := io.ReadAll(conn)
				host.received <- all
				io.WriteString(conn, rawReply)
			}()
		}
	}()
	return host
}

// awaitConnection waits until the gateway has opened its next connection to
// the host.
func (h *rawHost) awaitConnection(t *testing.T) {
	t.Helper()
	select {
	case <-h.arrived:
	case <-time.After(patience):
		t.Fatal("no connection arrived at the host")
	}
}

// next returns what the host received on its next connection.
func (h *rawHost) next(t *testing.T) []byte {
	t.Helper()
	select {
	case all := <-h.received:
		return all
	case <-time.After(patience):
		t.Fatal("nothing arrived at the host")
		return nil
	}
}

// untilClosed reads from a connection that the gateway is expected to close
// by itself, and returns what arrived before. It fails the test if the
// gateway keeps the connection open for longer than wait. A connection that
// the gateway closed while unread bytes waited may end with a reset instead
// of a clean end; both count as closed.
func untilClosed(t *testing.T, conn net.Conn, wait time.Duration) []byte {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(wait)); err != nil {
		t.Fatal(err)
	}
	all, err := io.ReadAll(conn)
	if errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the gateway kept the connection open for %v, want it closed (so far %q)", wait, all)
	}
	return all
}

// finishSending tells the other side that this side has sent everything,
// and keeps the connection open for the reply.
func finishSending(t *testing.T, conn net.Conn) {
	t.Helper()
	if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
}

// readAll returns everything the other side sends until it closes.
func readAll(t *testing.T, conn net.Conn) string {
	t.Helper()
	all, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("read until the connection closes: %v (so far %q)", err, all)
	}
	return string(all)
}

// The caller's slices stay the caller's: the gateway keeps copies, and hands
// out copies.
func TestGatewayKeepsItsOwnCopyOfWhatItIsGiven(t *testing.T) {
	given := []netip.Addr{loopback}
	g, err := Start(Config{Addresses: given})
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	given[0] = netip.MustParseAddr("192.0.2.1")
	g.Endpoints()[0].Service = "changed"

	if got := g.Endpoints()[0]; got.Service != ServiceDNS || got.Address.Addr() != loopback {
		t.Errorf("first endpoint = %v, want DNS on %v, whatever the caller did to its slices", got, loopback)
	}
}

// An error in the gateway's own code, a panic, does not leave a gateway
// behind that half works: it stops, forwards nothing more and says why.
func TestGatewayStopsAfterAnErrorOfItsOwn(t *testing.T) {
	world := &outside{}
	g, err := Start(Config{
		AllowList: allowList(t, "allowed.example"),
		Addresses: []netip.Addr{loopback},
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			panic("a bug in the gateway")
		},
		Connect: world.connect,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	select {
	case <-g.Failed():
		t.Fatal("the gateway reports an error before anything happened")
	default:
	}
	conn := connect(t, g, ServiceHTTP)

	if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: allowed.example\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	answer := untilClosed(t, conn, patience)

	select {
	case <-g.Failed():
	case <-time.After(patience):
		t.Fatal("the gateway did not report that it stopped")
	}
	if err := g.Err(); err == nil || !strings.HasPrefix(err.Error(), "internal error: a bug in the gateway\n") {
		t.Errorf("Err() = %v, want the internal error with its trace", err)
	}
	if len(answer) != 0 {
		t.Errorf("the gateway answered %q, want the connection closed", answer)
	}
	if _, err := net.DialTimeout("tcp", endpoint(t, g, ServiceHTTP), time.Second); err == nil {
		t.Error("the gateway still accepts connections after it stopped")
	}
}
