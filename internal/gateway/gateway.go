package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/grauzone-labs/prompt-jail/internal/terminal"
)

// Config says what a gateway allows and where it listens.
type Config struct {
	// Mode defaults to ModeAllowList when empty.
	Mode NetworkMode
	// Tailscale reserves tailnet addresses even for explicit grants.
	Tailscale bool
	// EgressAudit receives a JSON line for each permitted outbound attempt.
	// It is required in ModeFull and must return promptly on each Write.
	// The caller owns the writer and may close it after Gateway.Close.
	EgressAudit io.Writer
	// TCPForwards open dedicated TCP listeners for explicit host:port entries.
	TCPForwards []TCPForward
	// WorkstationServices open one TCP port per named workstation service.
	WorkstationServices []WorkstationService
	// AllowList grants access to specific host names. Nil grants no names.
	AllowList *AllowList
	// Addresses are the gateway's addresses on the sandbox's internal
	// network, at least one. The gateway listens on each of them and gives
	// them as the answer to a DNS query for an allowed name.
	Addresses []netip.Addr
	// Ports are the ports the gateway listens on. A gateway in a sandbox
	// uses StandardPorts, on which the programs in the agent container
	// expect the three services. A port of 0 lets the system choose one,
	// for each address, which Endpoints then reports; that is for tests and
	// for trying the gateway out, and it is what the zero value of Ports
	// means for all three.
	Ports Ports
	// Resolve looks up the addresses of a host outside the sandbox. The name
	// it is given is complete and ends in a dot. Nil means the resolver of
	// the gateway's own system.
	Resolve func(ctx context.Context, name string) ([]netip.Addr, error)
	// Connect opens a TCP connection to an address outside the sandbox. Nil
	// means the gateway's outbound network.
	//
	// To preserve replies after the client finishes sending, return a
	// connection whose CloseWrite succeeds. Otherwise the gateway closes
	// both sides when the client finishes sending.
	//
	// Resolve and Connect are the only two ways by which the gateway looks
	// anything up or opens a connection. It calls them only for permitted
	// destinations and never hands Connect a loopback,
	// unspecified or multicast address, nor an address found on the gateway's
	// machine when it checks before connecting. Link-local addresses are
	// accepted only for an explicitly configured IPv4 workstation address.
	// Both functions must return when their
	// context ends. The gateway ends it when the time for reaching a host
	// is up or when it stops, and Close waits for them.
	Connect func(ctx context.Context, to netip.AddrPort) (net.Conn, error)
}

// Ports are the ports of the gateway's three services.
type Ports struct {
	DNS  uint16 // DNS queries, over UDP and TCP
	TLS  uint16 // TLS connections, forwarded to port 443 of the named host
	HTTP uint16 // plain HTTP connections, forwarded to port 80 of the named host
}

// StandardPorts returns the ports on which programs in the agent container
// expect the three services: 53, 443 and 80.
func StandardPorts() Ports {
	return Ports{DNS: 53, TLS: tlsPort, HTTP: httpPort}
}

// The ports on which the gateway reaches an allowed host. They do not depend
// on the ports the gateway itself listens on.
const (
	tlsPort  = 443
	httpPort = 80
)

// limits bound what the programs in the agent container can make the
// gateway spend.
type limits struct {
	// naming is the time a client has to name its host: to send its TLS
	// ClientHello or the head of its HTTP request, or the next DNS query on
	// a TCP connection. A refusal response gets its own write deadline of
	// the same duration.
	naming time.Duration
	// dial limits how long the gateway spends looking up and connecting to
	// an allowed host. The first write to the host gets its own deadline of
	// the same duration.
	dial time.Duration
	// farewell is the time the gateway keeps reading from a client it has
	// refused, so that its answer arrives; see Gateway.refuse.
	farewell time.Duration
	// connections limits each of HTTP, TLS and the shared dedicated TCP
	// listener group. Further connections wait.
	connections int
	// dnsConnections is the number of DNS connections over TCP at a time.
	dnsConnections int
}

var defaultLimits = limits{
	naming:         10 * time.Second,
	dial:           10 * time.Second,
	farewell:       time.Second,
	connections:    512,
	dnsConnections: 32,
}

// A Service is one of the things the gateway does on a port.
type Service string

const (
	ServiceDNS         Service = "DNS"
	ServiceTLS         Service = "TLS"
	ServiceHTTP        Service = "HTTP"
	ServiceTCPForward  Service = "TCP forward"
	ServiceWorkstation Service = "workstation service"
)

// dedicatedTCPGroup is the shared admission key for dedicated listeners.
const dedicatedTCPGroup Service = "dedicated TCP group"

// An Endpoint is an address on which the gateway offers a service.
type Endpoint struct {
	Service Service
	Address netip.AddrPort
	// Target describes the fixed destination of a dedicated port.
	Target string
}

// A ListenError is a port that the gateway could not open.
type ListenError struct {
	Service Service
	Address netip.AddrPort
	// Err is the error of the system. errors.Is finds its cause, such as
	// syscall.EADDRINUSE.
	Err error
}

func (e *ListenError) Error() string {
	// The system's own words, without the call and the address that Go puts
	// before them.
	cause := e.Err
	var call *os.SyscallError
	if errors.As(e.Err, &call) {
		cause = call.Err
	}
	return fmt.Sprintf("cannot listen for %s on %v: %v", e.Service, e.Address, cause)
}

func (e *ListenError) Unwrap() error { return e.Err }

// Gateway is a running gateway.
type Gateway struct {
	outbound       outboundAccess
	egressAudit    io.Writer
	auditMu        sync.Mutex
	auditFailed    bool // protected by auditMu
	dedicatedPorts []dedicatedPort
	// addresses are those the gateway listens on and answers DNS queries
	// with.
	addresses []netip.Addr
	// interfaceAddresses reads the machine's current addresses. Tests
	// replace it to simulate changes without altering the network.
	interfaceAddresses func() ([]netip.Addr, error)
	resolve            func(ctx context.Context, name string) ([]netip.Addr, error)
	connect            func(ctx context.Context, to netip.AddrPort) (net.Conn, error)
	limits             limits
	endpoints          []Endpoint
	// places holds, for each service, one place for every connection it may
	// handle at a time.
	places map[Service]chan struct{}

	// ctx ends when the gateway stops.
	ctx    context.Context
	cancel context.CancelFunc
	// running counts the goroutines of the gateway.
	running sync.WaitGroup
	// failed is closed when the gateway stopped because of an error of its
	// own, which failure then holds.
	failed  chan struct{}
	failure error

	mu       sync.Mutex
	stopOnce sync.Once
	// open holds the listeners and every connection, so that stopping ends
	// them.
	open    map[*trackedCloser]struct{}
	stopped bool
}

type closer interface{ Close() error }

// A trackedCloser gives each open resource a comparable identity even
// when the connection itself is a non-comparable value.
type trackedCloser struct{ closer }

// NormalizeListenAddress checks that the gateway can use address in DNS
// answers and expresses IPv4-mapped addresses as IPv4. The operating system
// checks whether the machine can bind the address at startup.
func NormalizeListenAddress(address netip.Addr) (netip.Addr, error) {
	if address.Zone() != "" {
		return netip.Addr{}, errors.New("use an address without an IPv6 zone, because DNS answers carry only the address")
	}
	address = address.Unmap()
	switch {
	case !address.IsValid():
		return netip.Addr{}, errors.New("use an address such as 127.0.0.1 or ::1, without brackets or a port")
	case address.IsUnspecified():
		return netip.Addr{}, errors.New("this address stands for every address of a machine; use one address that this machine has, such as 127.0.0.1, because the gateway answers DNS queries with the address it listens on")
	case address.IsMulticast():
		return netip.Addr{}, errors.New("this address stands for a group of machines; use one address that this machine has, such as 127.0.0.1")
	}
	return address, nil
}

// Start opens the gateway's ports and begins to serve. The caller closes the
// gateway it returns.
func Start(cfg Config) (*Gateway, error) {
	return start(cfg, defaultLimits)
}

// start is Start with limits of the caller's choice, for tests.
func start(cfg Config, limits limits) (*Gateway, error) {
	return startWithInterfaceAddresses(cfg, limits, systemInterfaceAddresses)
}

// startWithInterfaceAddresses lets tests control which addresses are local
// without changing the machine's network interfaces.
func startWithInterfaceAddresses(cfg Config, limits limits, interfaceAddresses func() ([]netip.Addr, error)) (*Gateway, error) {
	if err := cfg.Mode.Validate(); err != nil {
		return nil, err
	}
	if cfg.Mode == "" {
		cfg.Mode = ModeAllowList
	}
	if cfg.Mode == ModeFull && cfg.EgressAudit == nil {
		return nil, errors.New("network mode full requires a writer for audit events")
	}
	if len(cfg.Addresses) == 0 {
		return nil, errors.New("the gateway needs an address to listen on")
	}
	outbound := outboundAccess{mode: cfg.Mode, tailscale: cfg.Tailscale, allowList: cfg.AllowList}
	addresses := make([]netip.Addr, 0, len(cfg.Addresses))
	for _, input := range cfg.Addresses {
		address, err := NormalizeListenAddress(input)
		if err != nil {
			return nil, fmt.Errorf("the gateway cannot listen on %q: %w", input.String(), err)
		}
		if outbound.isTailnetAddress(address) {
			return nil, fmt.Errorf("cannot listen on %v: %s", address, tailnetReservation)
		}
		if slices.Contains(addresses, address) {
			return nil, fmt.Errorf("the gateway is given the address %v twice", address)
		}
		addresses = append(addresses, address)
	}
	own, err := interfaceAddresses()
	if err != nil {
		return nil, fmt.Errorf("the gateway cannot read the addresses of its own machine, to which it must not forward: %w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	g := &Gateway{
		outbound:           outbound,
		egressAudit:        cfg.EgressAudit,
		addresses:          addresses,
		interfaceAddresses: interfaceAddresses,
		resolve:            cfg.Resolve,
		connect:            cfg.Connect,
		limits:             limits,
		places: map[Service]chan struct{}{
			ServiceDNS:        make(chan struct{}, limits.dnsConnections),
			ServiceTLS:        make(chan struct{}, limits.connections),
			ServiceHTTP:       make(chan struct{}, limits.connections),
			dedicatedTCPGroup: make(chan struct{}, limits.connections),
		},
		ctx:    ctx,
		cancel: cancel,
		failed: make(chan struct{}),
		open:   make(map[*trackedCloser]struct{}),
	}
	if g.resolve == nil {
		g.resolve = systemResolve
	}
	if g.connect == nil {
		g.connect = systemConnect
	}
	if err := g.configureDedicatedPorts(cfg, own); err != nil {
		cancel()
		return nil, err
	}
	if err := g.bindAndServe(cfg.Ports, g.bind); err != nil {
		g.Close()
		return nil, err
	}
	return g, nil
}

// bindAndServe opens the listeners for every address before starting any
// serve loop. On error the caller closes the listeners that were opened.
func (g *Gateway) bindAndServe(ports Ports, bind func(netip.Addr, Ports) ([]func(), error)) error {
	var serveLoops []func()
	for _, address := range g.addresses {
		bound, err := bind(address, ports)
		if err != nil {
			return err
		}
		serveLoops = append(serveLoops, bound...)
	}
	for _, serve := range serveLoops {
		g.run(serve)
	}
	return nil
}

// bind opens the listeners on address and returns their serve loops.
// The caller starts the loops after every listener has been bound.
func (g *Gateway) bind(address netip.Addr, ports Ports) ([]func(), error) {
	// Reserve the dedicated ports before any call that asks the system
	// to choose a port.
	serve, err := g.bindDedicatedPorts(address)
	if err != nil {
		return nil, err
	}
	queries, dnsConnections, err := listenDNS(address, ports.DNS)
	if err != nil {
		return nil, &ListenError{ServiceDNS, netip.AddrPortFrom(address, ports.DNS), err}
	}
	g.track(queries)
	g.track(dnsConnections)
	g.announce(ServiceDNS, dnsConnections)
	serve = append(serve,
		func() { g.answerQueries(queries) },
		func() { g.acceptQueries(dnsConnections) },
	)

	for _, forwarded := range []struct {
		protocol *protocol
		port     uint16
	}{{tlsProtocol, ports.TLS}, {httpProtocol, ports.HTTP}} {
		at := netip.AddrPortFrom(address, forwarded.port)
		listener, err := net.ListenTCP("tcp", net.TCPAddrFromAddrPort(at))
		if err != nil {
			return nil, &ListenError{forwarded.protocol.service, at, err}
		}
		g.track(listener)
		g.announce(forwarded.protocol.service, listener)
		serve = append(serve, func() { g.forward(listener, forwarded.protocol) })
	}
	return serve, nil
}

// listenDNS opens one port for DNS over TCP and over UDP: DNS uses both.
// When the system chooses the port, the port it chose for TCP can be taken
// for UDP; then it chooses again.
func listenDNS(address netip.Addr, port uint16) (*net.UDPConn, *net.TCPListener, error) {
	for attempt := 1; ; attempt++ {
		connections, err := net.ListenTCP("tcp", net.TCPAddrFromAddrPort(netip.AddrPortFrom(address, port)))
		if err != nil {
			return nil, nil, err
		}
		queries, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(boundTo(connections)))
		if err == nil {
			return queries, connections, nil
		}
		connections.Close()
		if port != 0 || attempt == 10 {
			return nil, nil, err
		}
	}
}

func boundTo(listener net.Listener) netip.AddrPort {
	return listener.Addr().(*net.TCPAddr).AddrPort()
}

func (g *Gateway) announce(service Service, listener net.Listener) {
	bound := boundTo(listener)
	g.endpoints = append(g.endpoints, Endpoint{
		Service: service, Address: netip.AddrPortFrom(bound.Addr().Unmap(), bound.Port()),
	})
}

// run starts one of the gateway's goroutines. A panic in it is an error in
// the gateway's own code. It does not end the process on the spot, with the
// exit code Go gives a panic; it stops the gateway, which then forwards
// nothing, and Failed and Err report it.
func (g *Gateway) run(task func()) {
	g.running.Go(func() {
		defer func() {
			if cause := recover(); cause != nil {
				g.fail(fmt.Errorf("internal error: %s\n%s", terminal.Line(fmt.Sprint(cause)), terminal.Text(string(debug.Stack()))))
			}
		}()
		task()
	})
}

// fail closes the gateway's ports and connections before reporting the failure.
func (g *Gateway) fail(err error) {
	g.stop()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.failure == nil {
		g.failure = err
		close(g.failed)
	}
}

// Failed returns a channel that is closed once the gateway has stopped
// because of an error of its own: its ports are closed by then. Err then
// returns the error.
func (g *Gateway) Failed() <-chan struct{} { return g.failed }

// Err returns the error that stopped the gateway, or nil.
func (g *Gateway) Err() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.failure
}

// track remembers a listener or a connection, so that stopping ends it. It
// returns nil and closes c when the gateway has stopped already.
func (g *Gateway) track(c closer) *trackedCloser {
	g.mu.Lock()
	if g.stopped {
		g.mu.Unlock()
		c.Close()
		return nil
	}
	open := &trackedCloser{c}
	g.open[open] = struct{}{}
	g.mu.Unlock()
	return open
}

// release closes c and forgets it.
func (g *Gateway) release(c *trackedCloser) {
	c.Close()
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.open, c)
}

// PermitsInbound reports whether the gateway's fixed network mode allows
// the workstation listener and optional tailnet listener to open.
func (g *Gateway) PermitsInbound() bool {
	return g != nil && g.outbound.mode != ModeNone
}

// ReservesAddress reports whether an address belongs to an egress listener
// or workstation service, or is reserved for Tailscale.
func (g *Gateway) ReservesAddress(address netip.Addr) bool {
	if g.outbound.isTailnetAddress(address) || g.outbound.isWorkstationAddress(address) {
		return true
	}
	for _, local := range g.addresses {
		if reservationKey(local) == reservationKey(address) {
			return true
		}
	}
	return false
}

// ReservesPort reports whether an egress listener uses this port on any
// gateway address, including ports assigned by the system.
func (g *Gateway) ReservesPort(port uint16) bool {
	for _, endpoint := range g.endpoints {
		if endpoint.Address.Port() == port {
			return true
		}
	}
	return false
}

// Endpoints returns where the gateway listens.
func (g *Gateway) Endpoints() []Endpoint {
	return slices.Clone(g.endpoints)
}

// stop closes the gateway's ports and every connection. It does not wait.
func (g *Gateway) stop() {
	g.stopOnce.Do(func() {
		g.cancel()
		g.mu.Lock()
		g.stopped = true
		open := g.open
		g.open = nil
		g.mu.Unlock()
		for c := range open {
			c.Close()
		}
	})
}

// Close stops the gateway: it closes its ports and every connection, and
// returns when nothing of it runs any more.
func (g *Gateway) Close() {
	g.stop()
	g.running.Wait()
}
