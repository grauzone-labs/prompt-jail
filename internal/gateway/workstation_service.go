package gateway

import (
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"

	"github.com/grauzone-labs/prompt-jail/internal/gateway/hostname"
)

const workstationDomain = "workstation.internal"

// WorkstationService grants access to one port on a workstation address
// reachable from the gateway.
type WorkstationService struct {
	// Name is a DNS label, presented as <name>.workstation.internal.
	Name        string
	Destination netip.AddrPort
}

// workstationAddressKey uses the embedded IPv4 address for IPv4-mapped,
// IPv4-translated, IPv4-compatible, well-known NAT64 (64:ff9b::/96) and
// 6to4 addresses. The gateway uses this key to store and check reservations.
// It dials the workstation service's pinned address. The backend network
// handles other schemes such as Teredo and network-specific NAT64 prefixes.
func workstationAddressKey(address netip.Addr) netip.Addr {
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

// reserveWorkstationAddress records a workstation service destination at startup.
func (outbound outboundAccess) reserveWorkstationAddress(address netip.Addr) {
	outbound.workstationAddresses[workstationAddressKey(address)] = struct{}{}
}

// isWorkstationAddress reports whether a DNS result matches a reservation.
func (outbound outboundAccess) isWorkstationAddress(address netip.Addr) bool {
	_, configured := outbound.workstationAddresses[workstationAddressKey(address)]
	return configured
}

func (g *Gateway) workstationForward(service WorkstationService, own []netip.Addr) (dedicatedPort, netip.Addr, error) {
	name, err := hostname.Normalize(service.Name)
	if err != nil || strings.Contains(name, ".") {
		return dedicatedPort{}, netip.Addr{}, fmt.Errorf("workstation service name %q must be one DNS label, such as model", service.Name)
	}
	to := service.Destination
	address := to.Addr().Unmap()
	var problem string
	switch {
	case to.Port() == 0:
		problem = "specify a port from 1 to 65535"
	case to.Addr().Zone() != "":
		problem = "specify an address without an IPv6 zone"
	case g.outbound.tailnetAddress(address):
		problem = "Tailscale reserves this address for the tailnet"
	case address.IsLoopback():
		problem = fmt.Sprintf("%v is a loopback address in the gateway's own network", address)
	case slices.Contains(g.addresses, address), slices.Contains(own, address):
		problem = fmt.Sprintf("%v is an address of the machine running the gateway", address)
	case address == netip.AddrFrom4([4]byte{169, 254, 169, 254}):
		problem = "the link-local instance metadata address is reserved"
	case address.Is4() && address.IsLinkLocalUnicast():
		// A fixed address supplied by the backend can be an IPv4 link-local
		// workstation mapping. Name-based forwarding still excludes it.
	case !outsideAddress(address, nil).IsValid():
		problem = "use a unicast workstation address that can be used without an IPv6 zone"
	}
	if problem != "" {
		return dedicatedPort{}, netip.Addr{}, fmt.Errorf("workstation service %q: %s", name, problem)
	}
	return dedicatedPort{
		host: name + "." + workstationDomain, listenPort: to.Port(), service: ServiceWorkstation,
		reach:  func() (net.Conn, error) { return g.reachWorkstation(address, to.Port()) },
		target: fmt.Sprintf("%s.%s:%d at %v", name, workstationDomain, to.Port(), netip.AddrPortFrom(address, to.Port())),
	}, address, nil
}
