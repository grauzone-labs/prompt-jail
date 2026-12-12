package gateway

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"time"
)

// The gateway reaches a host outside the sandbox in two steps that it keeps
// apart: it looks up the addresses of the name, and it connects to one of
// them. It filters destinations with outsideAddress and checks the current
// interface addresses before dialing and before forwarding. It connects to
// the numeric address it checked, so the name server cannot give a different
// answer for the connection.

// systemResolve looks up name with the resolver of the gateway's own system,
// on its outbound network.
func systemResolve(ctx context.Context, name string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", name)
}

// systemConnect opens a TCP connection on the gateway's outbound network.
func systemConnect(ctx context.Context, to netip.AddrPort) (net.Conn, error) {
	var dialer net.Dialer
	return dialer.DialContext(ctx, "tcp", to.String())
}

// unreached explains why the gateway could not connect to a permitted
// destination. It follows the host name in the refusal sent to the client.
//
// System errors can reveal addresses. The gateway reports these broad
// reasons to the agent container instead of the original errors.
type unreached string

const tailnetReservation = "Tailscale reserves this address for the tailnet"

func (u unreached) Error() string { return string(u) }

const (
	noAddress                  unreached = "no address was found for its name"
	noAddressOutside           unreached = "its name leads to no address outside the sandbox"
	noPermittedDestination     unreached = "no permitted public address was found for its name. For HTTP or TLS access to a non-public address, add an allow-list entry. If this host has a TCP forward, connect to its dedicated port"
	tailnetAddressReserved     unreached = "its name resolves to an address reserved for the tailnet"
	workstationAddressReserved unreached = "its name resolves to a reserved workstation address: use the workstation service's internal name and configured port"
	noConnection               unreached = "every connection attempt failed"
	connectionTimeUp           unreached = "the time for connecting ran out"
	noAddressCheck             unreached = "the addresses of this machine could not be checked"
)

// reach opens a connection to a port of a permitted host, within the time
// that limits.dial gives for the lookup and the connection together.
// A dial can return after its share of the time and still be usable while
// time remains on the overall budget and the context is active.
func (g *Gateway) reach(host string, port uint16, access hostAccess) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(g.ctx, g.limits.dial)
	defer cancel()
	deadline, _ := ctx.Deadline()
	// The dot at the end makes the name complete, so that the resolver
	// looks up exactly this name and adds no search domain to it.
	found, err := g.resolve(ctx, host+".")
	if ctx.Err() != nil || !time.Now().Before(deadline) {
		return nil, connectionTimeUp
	}
	if err != nil {
		found = nil
	}
	outside, err := g.outbound.destinations(found, g.addresses, access)
	if err != nil {
		return nil, err
	}
	return g.dialOutside(ctx, outside, port)
}

func (outbound outboundAccess) destinations(found, own []netip.Addr, access hostAccess) ([]netip.Addr, error) {
	if len(found) == 0 {
		if access == hostPublicOnly {
			return nil, noPermittedDestination
		}
		return nil, noAddress
	}
	var outside []netip.Addr
	refusal := noAddressOutside
	for _, address := range found {
		if outbound.isTailnetAddress(address) {
			refusal = tailnetAddressReserved
			continue
		}
		if outbound.isWorkstationAddress(address) {
			refusal = workstationAddressReserved
			continue
		}
		to := outsideAddress(address, own)
		if !to.IsValid() {
			continue
		}
		if access == hostPublicOnly && !publicAddress(to) {
			continue
		}
		outside = append(outside, to)
	}
	if len(outside) == 0 {
		if access == hostPublicOnly {
			return nil, noPermittedDestination
		}
		return nil, refusal
	}
	return outside, nil
}

// reservationKey uses the embedded IPv4 address for IPv4-mapped,
// IPv4-translated, IPv4-compatible, well-known NAT64 (64:ff9b::/96) and
// 6to4 addresses. Workstation, egress and tailnet reservations share this key.
// The backend network handles other schemes such as Teredo and
// network-specific NAT64 prefixes.
func reservationKey(address netip.Addr) netip.Addr {
	address = address.Unmap().WithZone("")
	if !address.Is6() {
		return address
	}
	// The IPv4-compatible prefix also contains :: and ::1. Neither can
	// be a workstation service destination or pass outsideAddress.
	bits := address.As16()
	switch {
	case wellKnownNAT64.Contains(address), ipv4Translated.Contains(address), ipv4Compatible.Contains(address):
		return netip.AddrFrom4([4]byte(bits[12:16]))
	case sixToFour.Contains(address):
		return netip.AddrFrom4([4]byte(bits[2:6]))
	default:
		return address
	}
}

// Even if the system has another route to a peer, never use it for the
// agent container. Check the same IPv4 aliases as workstation reservations.
func (outbound outboundAccess) isTailnetAddress(address netip.Addr) bool {
	if !outbound.tailscale {
		return false
	}
	ip := reservationKey(address)
	return sharedIPv4.Contains(ip) || tailscaleIPv6.Contains(ip)
}

var (
	sharedIPv4     = netip.MustParsePrefix("100.64.0.0/10")
	tailscaleIPv6  = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
	publicIPv6     = netip.MustParsePrefix("2000::/3") // IANA's assignable IPv6 global unicast space.
	wellKnownNAT64 = netip.MustParsePrefix("64:ff9b::/96")
	sixToFour      = netip.MustParsePrefix("2002::/16")
	ipv4Translated = netip.MustParsePrefix("::ffff:0:0:0/96")
	ipv4Compatible = netip.MustParsePrefix("::/96")
)

// The IANA special-purpose registries identify documentation, testing and
// other ranges that are unsuitable for automatic public access. The IPv6
// entries here are within the assignable range checked by publicAddress.
var nonPublicNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	sharedIPv4,
	netip.MustParsePrefix("168.63.129.16/32"), // Azure WireServer, a host platform address.
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/32"),
	netip.MustParsePrefix("2001:2::/48"),
	netip.MustParsePrefix("2001:10::/28"),
	netip.MustParsePrefix("2001:20::/28"),
	netip.MustParsePrefix("2001:db8::/32"),
	sixToFour,
	netip.MustParsePrefix("3fff::/20"),
}

func publicAddress(address netip.Addr) bool {
	if address.Is6() && !publicIPv6.Contains(address) {
		return false
	}
	if !address.IsGlobalUnicast() || address.IsPrivate() {
		return false
	}
	for _, block := range nonPublicNetworks {
		if block.Contains(address) {
			return false
		}
	}
	return true
}

func (g *Gateway) reachWorkstation(address netip.Addr, port uint16) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(g.ctx, g.limits.dial)
	defer cancel()
	return g.dialOutside(ctx, []netip.Addr{address}, port)
}

func (g *Gateway) dialOutside(ctx context.Context, outside []netip.Addr, port uint16) (net.Conn, error) {
	deadline, _ := ctx.Deadline()
	// Try the addresses in the order of the resolver. Each gets its share of
	// the time that is left, so that one address that does not answer does
	// not use up the time of the others.
	result := noAddressOutside
	for i, address := range outside {
		if ctx.Err() != nil || !time.Now().Before(deadline) {
			return nil, connectionTimeUp
		}
		// Read interface addresses for each attempt, since they can change
		// after startup or while another dial is in progress.
		own, err := g.interfaceAddresses()
		if err != nil {
			return nil, noAddressCheck
		}
		if slices.Contains(own, address) {
			continue
		}
		remaining := time.Until(deadline)
		if remaining <= 0 || ctx.Err() != nil {
			return nil, connectionTimeUp
		}
		share := remaining / time.Duration(len(outside)-i)
		attempt, done := context.WithTimeout(ctx, share)
		conn, err := g.connect(attempt, netip.AddrPortFrom(address, port))
		done()
		if err != nil {
			result = noConnection
			continue
		}
		// If the address became local during the dial, close the connection
		// before handing any client bytes to it.
		own, err = g.interfaceAddresses()
		if err != nil {
			conn.Close()
			return nil, noAddressCheck
		}
		// Deadline cancellation may still be pending when the dial returns.
		if ctx.Err() != nil || !time.Now().Before(deadline) {
			conn.Close()
			return nil, connectionTimeUp
		}
		if !slices.Contains(own, address) {
			return conn, nil
		}
		conn.Close()
	}
	if ctx.Err() != nil || !time.Now().Before(deadline) {
		return nil, connectionTimeUp
	}
	return nil, result
}

// outsideAddress normalizes a permitted destination or returns an invalid
// address when it refuses it. It checks resolved name-based destinations
// and is also used to validate workstation service addresses at startup.
//
// It refuses:
//
//   - the loopback addresses, on which services of the gateway's own
//     machine listen;
//   - own, the addresses the caller supplies. dialOutside also checks the
//     current interface addresses before dialing and before forwarding;
//   - link-local addresses, which reach neighbours on the same network and,
//     at 169.254.169.254, the metadata service of several cloud providers;
//   - the unspecified and the multicast addresses.
//
// Private addresses can be reached through explicit grants. For unlisted
// names in full mode, publicAddress applies an additional check. The
// surrounding backend network must isolate the workstation, other
// sandboxes and platform services from destinations granted by name.
func outsideAddress(to netip.Addr, own []netip.Addr) netip.Addr {
	// Judge IPv4-mapped addresses as IPv4.
	to = to.Unmap().WithZone("")
	switch {
	case !to.IsValid(), to.IsLoopback(), to.IsUnspecified(), to.IsLinkLocalUnicast(), to.IsMulticast():
		return netip.Addr{}
	case slices.Contains(own, to):
		return netip.Addr{}
	}
	return to
}

// systemInterfaceAddresses reads the machine's current interface addresses.
func systemInterfaceAddresses() ([]netip.Addr, error) {
	interfaces, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	return interfaceIPs(interfaces), nil
}

func interfaceIPs(interfaces []net.Addr) []netip.Addr {
	var own []netip.Addr
	for _, each := range interfaces {
		var ip net.IP
		switch each := each.(type) {
		case *net.IPNet:
			ip = each.IP
		case *net.IPAddr:
			ip = each.IP
		}
		if address, ok := netip.AddrFromSlice(ip); ok {
			own = append(own, address.Unmap())
		}
	}
	return own
}
