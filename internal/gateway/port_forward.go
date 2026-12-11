package gateway

import (
	"fmt"
	"net"
	"net/netip"
)

// PortForward opens one dedicated gateway port for a named TCP destination.
type PortForward struct {
	ListenPort uint16
	Host       string
	Port       uint16
}

// A TCP forward has a fixed target. Workstation services supply the
// address directly. The gateway resolves a regular entry's host on dial.
type tcpForward struct {
	host       string
	address    netip.Addr
	listenPort uint16
	port       uint16
}

func (g *Gateway) configurePortForwards(cfg Config, own []netip.Addr) error {
	g.portForwardNames = make(map[string]struct{})
	g.workstationAddresses = make(map[netip.Addr]struct{})
	used := map[uint16]Service{
		cfg.Ports.DNS: ServiceDNS, cfg.Ports.TLS: ServiceTLS, cfg.Ports.HTTP: ServiceHTTP,
	}
	add := func(entry tcpForward) error {
		if service, exists := used[entry.listenPort]; exists {
			return fmt.Errorf("TCP forwarding for %q cannot use gateway port %d, which is already used by %s", entry.host, entry.listenPort, service)
		}
		g.portForwards = append(g.portForwards, entry)
		g.portForwardNames[entry.host] = struct{}{}
		used[entry.listenPort] = ServiceTCP
		return nil
	}
	for _, entry := range cfg.PortForwards {
		host, err := hostName(entry.Host)
		if err != nil {
			return fmt.Errorf("TCP forwarding host %q %w", entry.Host, err)
		}
		if isWorkstationName(host) {
			return fmt.Errorf("TCP forwarding host %q is reserved for workstation services", host)
		}
		if entry.ListenPort == 0 || entry.Port == 0 {
			return fmt.Errorf("TCP forwarding for %q needs a nonzero gateway port and destination port", host)
		}
		if err := add(tcpForward{host: host, listenPort: entry.ListenPort, port: entry.Port}); err != nil {
			return err
		}
	}
	for _, service := range cfg.WorkstationServices {
		entry, err := g.workstationForward(service, own)
		if err != nil {
			return err
		}
		if _, exists := g.portForwardNames[entry.host]; exists {
			return fmt.Errorf("workstation service %q is configured more than once", entry.host)
		}
		if err := add(entry); err != nil {
			return err
		}
		g.workstationAddresses[entry.address] = struct{}{}
	}
	return nil
}

func (g *Gateway) bindPortForwards(address netip.Addr) ([]func(), error) {
	if g.mode == ModeNone {
		return nil, nil
	}
	var serve []func()
	for _, entry := range g.portForwards {
		at := netip.AddrPortFrom(address, entry.listenPort)
		listener, err := net.ListenTCP("tcp", net.TCPAddrFromAddrPort(at))
		if err != nil {
			return nil, &ListenError{ServiceTCP, at, err}
		}
		g.track(listener)
		g.announce(ServiceTCP, listener)
		serve = append(serve, func() {
			g.accept(listener, ServiceTCP, func(conn net.Conn) { g.forwardTCP(conn, entry) })
		})
	}
	return serve, nil
}

func (g *Gateway) forwardTCP(conn net.Conn, entry tcpForward) {
	if !g.auditEgress(entry.host) {
		return
	}
	var upstream net.Conn
	var err error
	if entry.address.IsValid() {
		upstream, err = g.reachWorkstation(entry.address, entry.port)
	} else {
		upstream, err = g.reach(entry.host, entry.port)
	}
	if err != nil {
		return
	}
	tracked := g.track(upstream)
	if tracked == nil {
		return
	}
	defer g.release(tracked)
	g.relay(conn, upstream)
}
