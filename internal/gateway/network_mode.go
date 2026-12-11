package gateway

import "fmt"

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
	hostReservedForWorkstation
	hostInvalid
)

func (g *Gateway) accessForName(named string) (string, hostAccess) {
	if g.mode == ModeNone {
		return "", hostBlockedByMode
	}
	name, listed := g.allowList.allowed(named)
	switch {
	case isReservedWorkstationName(name):
		return name, hostReservedForWorkstation
	case listed:
		return name, hostExplicitlyAllowed
	case g.mode == ModeFull && name != "":
		return name, hostPublicOnly
	case g.mode == ModeFull:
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
	case hostReservedForWorkstation:
		return fmt.Sprintf("the name %q is reserved for dedicated workstation service ports", named)
	case hostInvalid:
		return fmt.Sprintf("the request does not name a valid host: %q", named)
	default:
		return fmt.Sprintf("the host %q is not on the allow-list of this sandbox", named)
	}
}

func (g *Gateway) answersName(named string) bool {
	name, access := g.accessForName(named)
	_, dedicated := g.dedicatedNames[name]
	return access.permitsForwarding() || dedicated
}
