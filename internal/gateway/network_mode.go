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
	hostContainerAlias
	hostLoopbackName
	hostInvalid
)

// egressPolicy decides which names and resolved destinations the gateway
// can serve. Dedicated ports add their grants during startup.
type egressPolicy struct {
	mode                 NetworkMode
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

func (access hostAccess) restriction() string {
	switch access {
	case hostWorkstationName:
		return "is reserved for workstation services: use the workstation service's internal name and configured port"
	case hostContainerAlias:
		return "is a reserved container runtime alias: configure a workstation service for access to a workstation port"
	case hostLoopbackName:
		return "points to loopback: use a host name outside the gateway"
	default:
		return ""
	}
}

func (policy egressPolicy) accessForName(named string) (string, hostAccess) {
	if policy.mode == ModeNone {
		return "", hostBlockedByMode
	}
	name, listed := policy.allowList.allowed(named)
	restriction := nameRestriction(name)
	switch {
	case restriction != hostUnlisted:
		return name, restriction
	case listed:
		return name, hostExplicitlyAllowed
	case policy.mode == ModeFull && name != "":
		return name, hostPublicOnly
	case policy.mode == ModeFull:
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
	case hostWorkstationName, hostContainerAlias, hostLoopbackName:
		return fmt.Sprintf("the name %q %s", named, access.restriction())
	case hostInvalid:
		return fmt.Sprintf("the request does not name a valid host: %q", named)
	default:
		return fmt.Sprintf("the host %q is not on the allow-list of this sandbox", named)
	}
}

func (policy egressPolicy) answersName(named string) bool {
	name, access := policy.accessForName(named)
	_, dedicated := policy.dedicatedNames[name]
	return access.permitsForwarding() || (dedicated && (access == hostUnlisted || access == hostWorkstationName))
}
