package gateway

import (
	"fmt"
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

func (g *Gateway) workstationForward(service WorkstationService, own []netip.Addr) (tcpForward, error) {
	name, err := hostName(service.Name)
	if err != nil || strings.Contains(name, ".") {
		return tcpForward{}, fmt.Errorf("workstation service name %q must be one DNS label, such as model", service.Name)
	}
	to := service.Destination
	address := outsideAddress(to.Addr(), g.addresses)
	if !address.IsValid() || to.Addr().Zone() != "" || slices.Contains(own, address) || to.Port() == 0 {
		return tcpForward{}, fmt.Errorf("workstation service %q needs a nonzero port and a workstation address outside the gateway", name)
	}
	return tcpForward{
		host: name + "." + workstationDomain, address: address, listenPort: to.Port(), port: to.Port(),
	}, nil
}
