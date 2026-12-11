package gateway

import (
	"fmt"
	"net"
	"net/netip"
)

// TCPForward opens one dedicated gateway port for a named TCP destination.
type TCPForward struct {
	ListenPort uint16
	Host       string
	Port       uint16
}

// A TCP forward has one fixed target and knows how to reach it.
type dedicatedPort struct {
	host       string
	listenPort uint16
	service    Service
	reach      func() (net.Conn, error)
}

func (g *Gateway) configureDedicatedPorts(cfg Config, own []netip.Addr) error {
	g.dedicatedNames = make(map[string]struct{})
	g.workstationAddresses = make(map[netip.Addr]struct{})
	used := map[uint16]Service{
		cfg.Ports.DNS: ServiceDNS, cfg.Ports.TLS: ServiceTLS, cfg.Ports.HTTP: ServiceHTTP,
	}
	add := func(entry dedicatedPort) error {
		if service, exists := used[entry.listenPort]; exists {
			kind := "TCP forward"
			if entry.service == ServiceWorkstation {
				kind = "workstation service"
			}
			return fmt.Errorf("%s %q cannot use gateway port %d, which is already used by %s", kind, entry.host, entry.listenPort, service)
		}
		g.dedicatedPorts = append(g.dedicatedPorts, entry)
		g.dedicatedNames[entry.host] = struct{}{}
		used[entry.listenPort] = entry.service
		return nil
	}
	for _, entry := range cfg.TCPForwards {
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
		if err := add(dedicatedPort{
			host: host, listenPort: entry.ListenPort, service: ServiceTCPForward,
			reach: func() (net.Conn, error) { return g.reach(host, entry.Port, hostExplicitlyAllowed) },
		}); err != nil {
			return err
		}
	}
	for _, service := range cfg.WorkstationServices {
		entry, address, err := g.workstationForward(service, own)
		if err != nil {
			return err
		}
		if _, exists := g.dedicatedNames[entry.host]; exists {
			return fmt.Errorf("workstation service %q is configured more than once", entry.host)
		}
		if err := add(entry); err != nil {
			return err
		}
		g.workstationAddresses[address] = struct{}{}
	}
	return nil
}

func (g *Gateway) bindDedicatedPorts(address netip.Addr) ([]func(), error) {
	if g.mode == ModeNone {
		return nil, nil
	}
	var serve []func()
	for _, entry := range g.dedicatedPorts {
		at := netip.AddrPortFrom(address, entry.listenPort)
		listener, err := net.ListenTCP("tcp", net.TCPAddrFromAddrPort(at))
		if err != nil {
			return nil, &ListenError{entry.service, at, err}
		}
		g.track(listener)
		g.announce(entry.service, listener)
		serve = append(serve, func() {
			g.accept(listener, ServiceTCPForward, func(conn net.Conn) { g.forwardTCP(conn, entry) })
		})
	}
	return serve, nil
}

func (g *Gateway) forwardTCP(conn net.Conn, entry dedicatedPort) {
	if !g.auditEgress(entry.host) {
		return
	}
	upstream, err := entry.reach()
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
