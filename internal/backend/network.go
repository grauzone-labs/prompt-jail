package backend

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Peer is something that can be on a network of a sandbox. Its text is a
// name for the peer that does not change, not a text to show a user.
type Peer string

const (
	// PeerAgentContainer is the agent container of the sandbox.
	PeerAgentContainer Peer = "agent-container"
	// PeerGateway is the gateway of the sandbox.
	PeerGateway Peer = "gateway"
	// PeerForeign is anything that is not part of the sandbox: a container
	// of another sandbox, any other container, or the workstation.
	PeerForeign Peer = "foreign"
)

// Network is how a backend connected the two containers of a sandbox. Each
// of its two lists names a peer at most once.
//
// An adapter fills it, like all of Status, from what its backend lets it
// see. The contract suite asks for the whole report in every state of a
// sandbox, also before its first start, and fails a backend that reports
// less. Whether every backend lets an adapter see that much is not tried
// yet: it is one of the points of the hands-on network checks (ADR 0023).
// Until those checks are done, this type is provisional, like the
// interface. If one of them shows that a backend cannot report the network
// of a stopped sandbox, the rule of the suite is what changes.
//
// The report is about one sandbox. It cannot show what two sandboxes have
// in common that is neither a network of the agent container nor a route
// out, such as one gateway that serves both. That, too, is for the hands-on
// checks and for the security probes (issue #23).
type Network struct {
	// AgentContainerPeers is what shares a network with the agent
	// container: PeerGateway when the gateway of the sandbox does, and
	// PeerForeign, once, when anything else does.
	AgentContainerPeers []Peer
	// Outbound holds the containers of the sandbox that are on an outbound
	// network, a network with a route out: PeerGateway, PeerAgentContainer,
	// both or neither.
	Outbound []Peer
}

// Check returns nil when n is the one network that the interface asks every
// backend for: the agent container is on an internal network, the gateway
// is its only peer there, and the gateway is also on an outbound network.
// Otherwise it returns an error that says what differs. The package comment
// says what the two kinds of network are.
func (n Network) Check() error {
	switch {
	case len(n.AgentContainerPeers) == 0 && len(n.Outbound) == 0:
		return errors.New("the backend reports no network for the sandbox")
	case namedTwice(n.AgentContainerPeers) != "":
		return fmt.Errorf("the backend names %s twice among the peers of the agent container; a peer stands there at most once", namedTwice(n.AgentContainerPeers))
	case namedTwice(n.Outbound) != "":
		return fmt.Errorf("the backend names %s twice among what is on an outbound network; a peer stands there at most once", namedTwice(n.Outbound))
	case slices.Contains(n.AgentContainerPeers, PeerAgentContainer):
		return errors.New("the backend names the agent container among its own peers; its peers are what else shares a network with it")
	case slices.Contains(n.Outbound, PeerForeign):
		return errors.New("the backend names something outside the sandbox among what is on an outbound network; that list is for the two containers of the sandbox")
	case slices.Contains(n.Outbound, PeerAgentContainer):
		return errors.New("the backend reports the agent container on an outbound network; it must be on an internal network only")
	case !slices.Equal(n.AgentContainerPeers, []Peer{PeerGateway}):
		return fmt.Errorf("the backend reports that the agent container shares a network with %s; its only peer must be the gateway", inWords(n.AgentContainerPeers))
	case !slices.Equal(n.Outbound, []Peer{PeerGateway}):
		return fmt.Errorf("the backend reports %s on an outbound network; the gateway must be there, and nothing else", inWords(n.Outbound))
	}
	return nil
}

// namedTwice returns, in words, the first peer that stands in peers more
// than once, or "" when there is none.
func namedTwice(peers []Peer) string {
	for i, peer := range peers {
		if slices.Contains(peers[:i], peer) {
			return inWords([]Peer{peer})
		}
	}
	return ""
}

// inWords names the peers for a sentence: "nothing", "the gateway", or "the
// gateway and something outside the sandbox". A peer it does not know
// stands in quotes, with its control characters escaped.
func inWords(peers []Peer) string {
	if len(peers) == 0 {
		return "nothing"
	}
	words := make([]string, len(peers))
	for i, peer := range peers {
		switch peer {
		case PeerAgentContainer:
			words[i] = "the agent container"
		case PeerGateway:
			words[i] = "the gateway"
		case PeerForeign:
			words[i] = "something outside the sandbox"
		default:
			words[i] = "the unknown peer " + strconv.Quote(string(peer))
		}
	}
	return strings.Join(words, " and ")
}
