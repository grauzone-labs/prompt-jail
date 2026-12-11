package gateway

import (
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
)

const workstationDomain = "workstation.internal"

// WorkstationService grants access to one port on a workstation address
// reachable from the gateway.
type WorkstationService struct {
	// Name is a DNS label, presented as <name>.workstation.internal.
	Name        string
	Destination netip.AddrPort
}

func isWorkstationName(host string) bool {
	return host == workstationDomain || strings.HasSuffix(host, "."+workstationDomain)
}

func (g *Gateway) workstationForward(service WorkstationService, own []netip.Addr) (tcpForward, netip.Addr, error) {
	name, err := hostName(service.Name)
	if err != nil || strings.Contains(name, ".") {
		return tcpForward{}, netip.Addr{}, fmt.Errorf("workstation service name %q must be one DNS label, such as model", service.Name)
	}
	to := service.Destination
	address := to.Addr().Unmap()
	var problem string
	switch {
	case to.Port() == 0:
		problem = "specify a port from 1 to 65535"
	case to.Addr().Zone() != "":
		problem = "specify an address without an IPv6 zone"
	case address.IsLoopback():
		problem = fmt.Sprintf("%v is a loopback address in the gateway's own network", address)
	case slices.Contains(g.addresses, address), slices.Contains(own, address):
		problem = fmt.Sprintf("%v is an address of the machine running the gateway", address)
	case !outsideAddress(address, nil).IsValid():
		problem = "use a unicast workstation address that is neither unspecified nor link-local"
	}
	if problem != "" {
		return tcpForward{}, netip.Addr{}, fmt.Errorf("workstation service %q: %s", name, problem)
	}
	return tcpForward{
		host: name + "." + workstationDomain, listenPort: to.Port(), service: ServiceWorkstation,
		reach: func() (net.Conn, error) { return g.reachWorkstation(address, to.Port()) },
	}, address, nil
}
