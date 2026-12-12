package access

import (
	"fmt"
	"net/netip"
	"strings"
	"sync"
)

// RouteHistory binds each tool host name to its first destination. Browsers
// keep cookies after a route disappears and can send them on other ports.
// Use one zero-initialized history for every listener in a gateway process.
type RouteHistory struct {
	mu      sync.Mutex
	targets map[string]netip.AddrPort
}

// The file size limit bounds one policy, but a sequence of reloads can
// introduce arbitrarily many names. Never evict a binding to make room.
const maxToolNames = 4096

func (h *RouteHistory) bind(agentContainer netip.Addr, routes map[string]route, token string) error {
	h.mu.Lock()
	defer h.mu.Unlock()

	var conflict string
	count := len(h.targets)
	for name, route := range routes {
		target, known := h.targets[name]
		if !known {
			count++
		} else if target != netip.AddrPortFrom(agentContainer, route.port) {
			// Report the same conflict regardless of map iteration order.
			if conflict == "" || name < conflict {
				conflict = name
			}
		}
	}
	if conflict != "" {
		// The host name was lowercased before the lookup.
		name := strings.ReplaceAll(conflict, strings.ToLower(token), "<access token>")
		return fmt.Errorf("access route %q was already used for a different agent container address or port. Use a new host name for the new destination", name)
	}
	if count > maxToolNames {
		return fmt.Errorf("the gateway can remember at most %d distinct tool host names per process. Keep only existing names and their original destinations in routes", maxToolNames)
	}

	// A rejected policy must not claim any new names.
	if h.targets == nil {
		h.targets = make(map[string]netip.AddrPort, len(routes))
	}
	for name, route := range routes {
		h.targets[name] = netip.AddrPortFrom(agentContainer, route.port)
	}
	return nil
}
