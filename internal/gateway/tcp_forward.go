package gateway

import (
	"fmt"
	"net"
	"net/netip"
	"strings"
)

// TCPForward opens one dedicated gateway port for a named TCP destination.
type TCPForward struct {
	ListenPort uint16
	Host       string
	Port       uint16
}

// A dedicated port has one fixed target and knows how to reach it.
type dedicatedPort struct {
	host       string
	listenPort uint16
	service    Service
	target     string
	reach      func() (net.Conn, error)
}

func (port dedicatedPort) description() string {
	if port.service == ServiceWorkstation {
		return fmt.Sprintf("workstation service %q", strings.TrimSuffix(port.host, "."+workstationDomain))
	}
	return fmt.Sprintf("TCP forward for %q", port.host)
}

func (g *Gateway) configureDedicatedPorts(cfg Config, own []netip.Addr) error {
	g.dedicatedNames = make(map[string]struct{})
	g.workstationAddresses = make(map[netip.Addr]struct{})
	used := map[uint16]string{
		cfg.Ports.DNS: string(ServiceDNS), cfg.Ports.TLS: string(ServiceTLS), cfg.Ports.HTTP: string(ServiceHTTP),
	}
	add := func(entry dedicatedPort) error {
		if service, exists := used[entry.listenPort]; exists {
			return fmt.Errorf("%s cannot use gateway port %d, which is already used by %s", entry.description(), entry.listenPort, service)
		}
		g.dedicatedPorts = append(g.dedicatedPorts, entry)
		g.dedicatedNames[entry.host] = struct{}{}
		used[entry.listenPort] = entry.description()
		return nil
	}
	for _, entry := range cfg.TCPForwards {
		host, err := hostName(entry.Host)
		if err != nil {
			return fmt.Errorf("TCP forward host %q %w: use a DNS host name for the destination", entry.Host, err)
		}
		if isReservedWorkstationName(host) {
			return fmt.Errorf("TCP forward host %q is reserved for workstation services", host)
		}
		if host == "localhost" || strings.HasSuffix(host, ".localhost") {
			return fmt.Errorf("TCP forward for %q points to loopback: use a host name outside the gateway", host)
		}
		if entry.ListenPort == 0 || entry.Port == 0 {
			return fmt.Errorf("TCP forward for %q needs a nonzero gateway port and destination port", host)
		}
		if err := add(dedicatedPort{
			host: host, listenPort: entry.ListenPort, service: ServiceTCPForward,
			reach:  func() (net.Conn, error) { return g.reach(host, entry.Port, hostExplicitlyAllowed) },
			target: fmt.Sprintf("%s:%d", host, entry.Port),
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
			return fmt.Errorf("%s is configured more than once", entry.description())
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
		g.endpoints = append(g.endpoints, Endpoint{Service: entry.service, Address: at, Target: entry.target})
		serve = append(serve, func() {
			g.accept(listener, dedicatedTCPGroup, func(conn net.Conn) { g.forwardTCP(conn, entry) })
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
