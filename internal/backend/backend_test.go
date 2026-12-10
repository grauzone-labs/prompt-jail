package backend_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
)

// local declares what a backend on the workstation declares, and remote
// what a backend on another machine declares.
var (
	local  = backend.Declaration{Name: "local", Description: "A backend on the workstation", Capabilities: []backend.Capability{backend.CanShareFolders}}
	remote = backend.Declaration{Name: "remote", Description: "A backend on another machine"}
)

func TestIdentifierIsValidWhenItIsShortAndHoldsNoCharacterWithAMeaning(t *testing.T) {
	for id, valid := range map[backend.ID]bool{
		"a":                                 true,
		"7":                                 true,
		"demo":                              true,
		"demo-2":                            true,
		"3f9a1c0e":                          true,
		backend.ID(strings.Repeat("a", 40)): true,
		"":                                  false,
		backend.ID(strings.Repeat("a", 41)): false,
		"-demo":                             false,
		"demo-":                             false,
		"--help":                            false,
		"Demo":                              false,
		"de mo":                             false,
		"de_mo":                             false,
		"de.mo":                             false,
		"de/mo":                             false,
		"../demo":                           false,
		"demo\n":                            false,
		"dömo":                              false,
		"demo;rm":                           false,
		"demo\x00":                          false,
		"demo:latest":                       false,
		"demo,readonly":                     false,
		"$(demo)":                           false,
		backend.ID(strings.Repeat("a", 39) + "-"): false,
	} {
		err := id.Validate()

		if valid && err != nil {
			t.Errorf("identifier %q: %v, want it valid", id, err)
		}
		if !valid && !errors.Is(err, backend.ErrInvalidID) {
			t.Errorf("identifier %q: error %v, want one that wraps ErrInvalidID", id, err)
		}
	}
}

func TestDeclarationIsValidWhenItsNameCanBeTypedAndItCanBeShownOnOneLine(t *testing.T) {
	valid := backend.Declaration{Name: "podman", Description: "Podman on Linux", Capabilities: []backend.Capability{backend.CanShareFolders}}
	if err := valid.Validate(); err != nil {
		t.Errorf("the declaration %+v: %v, want it valid", valid, err)
	}
	// The description counts characters, not bytes: this one has 60.
	withoutCapabilities := backend.Declaration{Name: "proxmox-2", Description: "LXC containers on a Proxmox VE server in Zürich" + strings.Repeat("é", 13)}
	if err := withoutCapabilities.Validate(); err != nil {
		t.Errorf("the declaration %+v: %v, want it valid", withoutCapabilities, err)
	}

	for name, change := range map[string]func(d *backend.Declaration){
		"no name":                           func(d *backend.Declaration) { d.Name = "" },
		"a name with an uppercase letter":   func(d *backend.Declaration) { d.Name = "Podman" },
		"a name of two words":               func(d *backend.Declaration) { d.Name = "pod man" },
		"a name that starts like an option": func(d *backend.Declaration) { d.Name = "-podman" },
		"a name that steers the terminal":   func(d *backend.Declaration) { d.Name = "podman\x1b[31m" },
		"a name of 33 characters":           func(d *backend.Declaration) { d.Name = strings.Repeat("p", 33) },
		"no description":                    func(d *backend.Declaration) { d.Description = "" },
		"a description of two lines":        func(d *backend.Declaration) { d.Description = "Podman\non Linux" },
		"a description with a tab":          func(d *backend.Declaration) { d.Description = "Podman\ton Linux" },
		"a description that steers the terminal": func(d *backend.Declaration) {
			d.Description = "Podman\x1b[2J"
		},
		"a description that reverses the reading direction": func(d *backend.Declaration) {
			d.Description = "Podman \u202e on Linux"
		},
		"a description that ends in a space": func(d *backend.Declaration) { d.Description = "Podman on Linux " },
		"a description with a byte that is not valid UTF-8": func(d *backend.Declaration) {
			d.Description = "Podman \xff"
		},
		"a description with the one-byte form of an escape sequence": func(d *backend.Declaration) {
			d.Description = "Podman \x9b2J"
		},
		"a description of 61 characters": func(d *backend.Declaration) { d.Description = strings.Repeat("p", 61) },
		"a capability that is not known": func(d *backend.Declaration) {
			d.Capabilities = []backend.Capability{"time-travel"}
		},
		"a capability declared twice": func(d *backend.Declaration) {
			d.Capabilities = []backend.Capability{backend.CanShareFolders, backend.CanShareFolders}
		},
	} {
		declaration := valid
		change(&declaration)
		if err := declaration.Validate(); err == nil {
			t.Errorf("a declaration with %s, %+v, is valid, want it refused", name, declaration)
		}
	}
}

func TestRequestWithoutSharedFoldersIsAcceptedForEveryBackend(t *testing.T) {
	for _, declaration := range []backend.Declaration{local, remote} {
		if err := backend.CheckRequest(declaration, backend.SandboxRequest{ID: "demo"}); err != nil {
			t.Errorf("CheckRequest for the backend %q: %v, want the request accepted", declaration.Name, err)
		}
	}
}

func TestRequestWithASharedFolderIsRefusedForABackendThatCannotShareFolders(t *testing.T) {
	request := backend.SandboxRequest{ID: "demo", SharedFolders: []backend.SharedFolder{
		{WorkstationPath: "/home/dev/project", AgentContainerPath: "/workspace", Writable: true},
	}}

	if err := backend.CheckRequest(local, request); err != nil {
		t.Errorf("CheckRequest for a backend that declares shared folders: %v, want the request accepted", err)
	}

	err := backend.CheckRequest(remote, request)

	var missing *backend.MissingCapabilityError
	if !errors.As(err, &missing) {
		t.Fatalf("CheckRequest for a backend without shared folders: error %v, want a *MissingCapabilityError", err)
	}
	if want := (backend.MissingCapabilityError{Backend: "remote", Capability: backend.CanShareFolders}); *missing != want {
		t.Errorf("the refusal is %+v, want %+v", *missing, want)
	}
	if want := `the backend "remote" does not have the capability "shared-folders"`; err.Error() != want {
		t.Errorf("the refusal reads %q, want %q", err.Error(), want)
	}
}

func TestRequestWithAnIdentifierThatIsNotValidIsRefusedBeforeItsCapabilitiesAreChecked(t *testing.T) {
	request := backend.SandboxRequest{ID: "--help", SharedFolders: []backend.SharedFolder{{WorkstationPath: "/home/dev/project", AgentContainerPath: "/workspace"}}}

	err := backend.CheckRequest(remote, request)

	if !errors.Is(err, backend.ErrInvalidID) {
		t.Errorf("CheckRequest: error %v, want one that wraps ErrInvalidID", err)
	}
}

func TestOnlyTheOneNetworkOfTheInterfacePassesTheCheck(t *testing.T) {
	asked := backend.Network{
		AgentContainerPeers: []backend.Peer{backend.PeerGateway},
		Outbound:            []backend.Peer{backend.PeerGateway},
	}
	if err := asked.Check(); err != nil {
		t.Errorf("the network %+v: %v, want it accepted", asked, err)
	}

	for _, tc := range []struct {
		name    string
		network backend.Network
		want    string
	}{
		{
			name: "no network",
			want: "the backend reports no network for the sandbox",
		},
		{
			name:    "the agent container has no peer",
			network: backend.Network{Outbound: []backend.Peer{backend.PeerGateway}},
			want:    "the backend reports that the agent container shares a network with nothing; its only peer must be the gateway",
		},
		{
			name: "the agent container has a peer outside the sandbox",
			network: backend.Network{
				AgentContainerPeers: []backend.Peer{backend.PeerGateway, backend.PeerForeign},
				Outbound:            []backend.Peer{backend.PeerGateway},
			},
			want: "the backend reports that the agent container shares a network with the gateway and something outside the sandbox; its only peer must be the gateway",
		},
		{
			name: "the agent container's only peer is outside the sandbox",
			network: backend.Network{
				AgentContainerPeers: []backend.Peer{backend.PeerForeign},
				Outbound:            []backend.Peer{backend.PeerGateway},
			},
			want: "the backend reports that the agent container shares a network with something outside the sandbox; its only peer must be the gateway",
		},
		{
			name: "the agent container has two gateways",
			network: backend.Network{
				AgentContainerPeers: []backend.Peer{backend.PeerGateway, backend.PeerGateway},
				Outbound:            []backend.Peer{backend.PeerGateway},
			},
			want: "the backend names the gateway twice among the peers of the agent container; a peer stands there at most once",
		},
		{
			name: "the agent container is among its own peers",
			network: backend.Network{
				AgentContainerPeers: []backend.Peer{backend.PeerGateway, backend.PeerAgentContainer},
				Outbound:            []backend.Peer{backend.PeerGateway},
			},
			want: "the backend names the agent container among its own peers; its peers are what else shares a network with it",
		},
		{
			name: "something outside the sandbox is on an outbound network",
			network: backend.Network{
				AgentContainerPeers: []backend.Peer{backend.PeerGateway},
				Outbound:            []backend.Peer{backend.PeerGateway, backend.PeerForeign},
			},
			want: "the backend names something outside the sandbox among what is on an outbound network; that list is for the two containers of the sandbox",
		},
		{
			name: "the gateway is on an outbound network twice",
			network: backend.Network{
				AgentContainerPeers: []backend.Peer{backend.PeerGateway},
				Outbound:            []backend.Peer{backend.PeerGateway, backend.PeerGateway},
			},
			want: "the backend names the gateway twice among what is on an outbound network; a peer stands there at most once",
		},
		{
			name: "the agent container is on an outbound network",
			network: backend.Network{
				AgentContainerPeers: []backend.Peer{backend.PeerGateway},
				Outbound:            []backend.Peer{backend.PeerGateway, backend.PeerAgentContainer},
			},
			want: "the backend reports the agent container on an outbound network; it must be on an internal network only",
		},
		{
			name: "only the agent container is on an outbound network",
			network: backend.Network{
				AgentContainerPeers: []backend.Peer{backend.PeerGateway},
				Outbound:            []backend.Peer{backend.PeerAgentContainer},
			},
			want: "the backend reports the agent container on an outbound network; it must be on an internal network only",
		},
		{
			name:    "the gateway is on no outbound network",
			network: backend.Network{AgentContainerPeers: []backend.Peer{backend.PeerGateway}},
			want:    "the backend reports nothing on an outbound network; the gateway must be there, and nothing else",
		},
		{
			name: "a peer of an unknown kind",
			network: backend.Network{
				AgentContainerPeers: []backend.Peer{"router\x1b[2J"},
				Outbound:            []backend.Peer{backend.PeerGateway},
			},
			want: `the backend reports that the agent container shares a network with the unknown peer "router\x1b[2J"; its only peer must be the gateway`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.network.Check()

			if err == nil || err.Error() != tc.want {
				t.Errorf("the check of the network %+v returns %v, want the error %q", tc.network, err, tc.want)
			}
		})
	}
}
