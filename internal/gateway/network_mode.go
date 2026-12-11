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
		return fmt.Errorf("unknown network mode %q; use allowlist, none or full", mode)
	}
}

func (g *Gateway) namedHost(named string) (string, bool) {
	var name string
	var allowed bool
	switch g.mode {
	case ModeNone:
		return "", false
	case ModeFull:
		var err error
		name, err = hostName(named)
		allowed = err == nil
	default:
		name, allowed = g.allowList.allowed(named)
	}
	return name, allowed && !isWorkstationName(name)
}

func (g *Gateway) answersName(named string) bool {
	if _, allowed := g.namedHost(named); allowed {
		return true
	}
	if g.mode == ModeNone || len(g.portForwardNames) == 0 {
		return false
	}
	name, err := hostName(named)
	if err != nil {
		return false
	}
	_, allowed := g.portForwardNames[name]
	return allowed
}

// needsPublicAddress treats names explicitly granted to the sandbox like
// allow-list entries, even in full mode.
func (g *Gateway) needsPublicAddress(host string) bool {
	if g.mode != ModeFull {
		return false
	}
	_, listed := g.allowList.allowed(host)
	return !listed
}
