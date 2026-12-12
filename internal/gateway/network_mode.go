package gateway

import (
	"fmt"
	"net/netip"
	"strings"
)

// NetworkMode selects which outbound connections the gateway permits.
type NetworkMode string

const (
	ModeAllowList NetworkMode = "allowlist"
	ModeNone      NetworkMode = "none"
	ModeFull      NetworkMode = "full"
)

// Validate reports whether mode is a supported network mode.
func (mode NetworkMode) Validate() error {
	switch mode {
	case "", ModeAllowList, ModeNone, ModeFull:
		return nil
	default:
		return fmt.Errorf("unknown network mode %q: use allowlist, none or full", mode)
	}
}

type hostAccess uint8

const (
	hostUnlisted hostAccess = iota
	hostExplicitlyAllowed
	hostPublicOnly
	hostBlockedByMode
	hostWorkstationName
	hostWorkstationService
	hostContainerAlias
	hostLoopbackName
	hostInvalid
)

// outboundAccess decides which names and destinations the network mode
// and configured openings permit. Dedicated ports are added at startup.
type outboundAccess struct {
	mode                 NetworkMode
	tailscale            bool
	allowList            *AllowList
	dedicatedNames       map[string]struct{}
	workstationAddresses map[netip.Addr]struct{}
}

func nameRestriction(name string) hostAccess {
	switch name {
	case "host.containers.internal", "host.docker.internal", "gateway.containers.internal", "gateway.docker.internal":
		return hostContainerAlias
	}
	switch {
	case name == workstationDomain, strings.HasSuffix(name, "."+workstationDomain):
		return hostWorkstationName
	case name == "localhost", strings.HasSuffix(name, ".localhost"):
		return hostLoopbackName
	default:
		return hostUnlisted
	}
}

func (access hostAccess) configurationProblem() string {
	switch access {
	case hostWorkstationName:
		return "is reserved for workstation services: replace this entry with a workstation service grant"
	case hostContainerAlias:
		return "is a reserved container runtime alias: configure a workstation service for access to a workstation port"
	case hostLoopbackName:
		return "points to loopback: use a host name outside the gateway"
	default:
		return ""
	}
}

func (outbound outboundAccess) accessForName(named string) (string, hostAccess) {
	if outbound.mode == ModeNone {
		return "", hostBlockedByMode
	}
	name, listed := outbound.allowList.allowed(named)
	restriction := nameRestriction(name)
	switch {
	case restriction == hostWorkstationName:
		if _, configured := outbound.dedicatedNames[name]; configured {
			return name, hostWorkstationService
		}
		return name, hostWorkstationName
	case restriction != hostUnlisted:
		return name, restriction
	case listed:
		return name, hostExplicitlyAllowed
	case outbound.mode == ModeFull && name != "":
		return name, hostPublicOnly
	case outbound.mode == ModeFull:
		return "", hostInvalid
	default:
		return name, hostUnlisted
	}
}

func (access hostAccess) permitsForwarding() bool {
	return access == hostExplicitlyAllowed || access == hostPublicOnly
}

func (access hostAccess) denial(named string) string {
	switch access {
	case hostBlockedByMode:
		return "the network mode of this sandbox is none"
	case hostWorkstationName:
		return fmt.Sprintf("no workstation service is configured for %q", named)
	case hostWorkstationService:
		return fmt.Sprintf("for workstation service %q, connect to its dedicated port. The HTTP and TLS listeners refuse workstation service names", named)
	case hostContainerAlias, hostLoopbackName:
		return fmt.Sprintf("the name %q %s", named, access.configurationProblem())
	case hostInvalid:
		return fmt.Sprintf("the request does not name a valid host: %q", named)
	default:
		return fmt.Sprintf("the host %q is not on the allow-list of this sandbox", named)
	}
}

func (outbound outboundAccess) answersName(named string) bool {
	name, access := outbound.accessForName(named)
	if access == hostUnlisted {
		_, forwarded := outbound.dedicatedNames[name]
		return forwarded
	}
	return access.permitsForwarding() || access == hostWorkstationService
}
