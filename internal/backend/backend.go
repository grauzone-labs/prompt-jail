// Package backend is the common backend interface: what prompt-jail asks of
// a backend, a technology that runs sandboxes, such as Podman, WSL Containers
// or Proxmox LXC.
//
// The rest of prompt-jail reaches a backend through the Backend interface
// and knows nothing else about it. An adapter is the code that implements the
// interface for one backend. No adapter exists yet; the first is the one for
// Podman (issue #22). Until the network of a sandbox has been tried by hand
// on all three backends, the interface is provisional (ADR 0023).
//
// # The words
//
// The glossary in CONTEXT.md at the root of the repository defines the words
// of the project. A word that this package adds to them, such as
// declaration or contract suite, is explained where it first appears. From
// the glossary, the package needs these most:
//
//   - A sandbox is what prompt-jail creates for an agent to run in. It
//     consists of two containers, the network between them and its volumes,
//     the storage that belongs to it.
//   - The agent container is the container in which the agent runs. It is
//     the part that must not reach anything it was not given.
//   - The gateway is the second container, which prompt-jail owns. Every
//     connection of the agent container goes through it, and it decides
//     which may pass. That works only as long as the agent container has no
//     way around the gateway.
//   - The workstation is the machine on which the user runs prompt-jail.
//
// # What the interface covers
//
// The interface speaks of the sandbox as a whole: a backend creates, starts,
// stops and deletes a sandbox and reports its Status. It has no operation
// for one container or one network, so a backend is free in how it builds a
// sandbox: WSL Containers gives each sandbox a virtual machine of its own
// (ADR 0016), and Proxmox takes a network that an administrator prepared
// (ADR 0013).
//
// The interface holds what these operations and the two subjects below
// need, and nothing more yet. The issues that add to a sandbox extend it:
// what the two containers run, which additional volumes they use, and
// running a command in the agent container.
//
// # Capabilities
//
// Backends differ in what they can do. A backend on another machine, such as
// Proxmox, cannot share a folder from the workstation. A capability is
// something a backend declares it can do. KnownCapabilities lists them all,
// and the Declaration of a backend lists the ones it has.
//
// A request for a sandbox that needs a capability the backend has not
// declared is refused with a MissingCapabilityError, before anything is
// created. CheckRequest decides that in one place, for every backend. It
// needs only the declaration, so a command can refuse before it reaches a
// backend. The doc comment of KnownCapabilities lists what a new capability
// needs.
//
// # The network
//
// About networks, the interface asks every backend for one thing, which
// ADR 0001 and ADR 0023 call the one narrow network capability. The agent
// container is on an internal network: a network that has no route out to
// other networks, such as the internet, and to which nothing outside the
// sandbox is connected. The gateway is its only peer there: nothing else
// shares that network with the agent container. And the gateway is also on
// an outbound network, a network that has a route out. Every backend must
// provide this, so it is not among the capabilities a backend declares.
//
// No operation and no field of a request names a network. A backend reports
// the network it built in Status, and Network.Check says whether it is the
// one asked for. If the network of a sandbox ever has to be built another
// way (ADR 0023), Network and its Check are the one place in the interface
// that changes.
//
// The contract suite of package backendtest, which holds the rules of this
// interface as tests, makes that check for every adapter. The check is also
// for the code that starts a sandbox: a sandbox whose reported network
// fails it must not be left running.
//
// # Adding an adapter
//
//  1. Implement Backend in a package of its own. Declaration returns what
//     the backend declares: its name, a description and its capabilities.
//  2. In every operation but Declaration, refuse before the adapter reaches
//     its backend: a context that is already done, cancelled or past its
//     deadline, with an error that wraps the error of the context; in
//     Create, what CheckRequest refuses; in the other operations, an
//     identifier that ID.Validate refuses. When a call deserves two
//     refusals, the adapter chooses which one it returns. Wrap the error
//     that CheckRequest or Validate returns, so that errors.Is and
//     errors.As still find it. The doc comment of Backend names the other
//     errors an operation returns, including ErrNotFound and ErrExists. Return
//     ErrExists from Create only for an identifier already in use before
//     the call, with all backend objects left as they were.
//  3. Build the names of the things the adapter creates on its backend from
//     the identifier of the sandbox, the way the doc comment of ID asks.
//     Label those objects with the identifier and SandboxRequest.EffectiveName.
//     Check the expected name even when only volumes remain.
//     Keep sandbox volumes on Delete unless DeleteOptions.RemoveVolumes is set.
//  4. Fill Status from what the backend lets the adapter see, not from what
//     the adapter meant to build.
//  5. Run the contract suite against the real backend, in a test of the
//     adapter. The doc comment of backendtest.Run shows the test to write.
//  6. Put the declaration of the adapter in the place of the one that the
//     command-line interface holds for the backend (knownBackends in
//     package cli), so that the command-line interface shows what the
//     adapter declares. The command-line interface shows the same backends
//     on every operating system. An adapter that is built for one operating
//     system only therefore keeps its declaration where the build for every
//     operating system can read it: in a file of its package that is built
//     for all of them. Where the adapter is available, set the Adapter
//     field on the same registration. The lifecycle commands refuse
//     duplicate declarations, even without an adapter. An adapter must
//     match the registered name, description and capabilities.
//  7. Supply the adapter's []PrerequisiteCheck in the Prerequisites field
//     of its registration in internal/cli's knownBackends function. Build
//     the checks with the configuration they need. Keep the declaration
//     available to backend list and omit checks where the adapter cannot
//     run. For an applicable check with a known missing setting, report it
//     as missing and explain how to configure it.
//     Register checks shared by backends in internal/cli's
//     sharedPrerequisites function. See PrerequisiteCheck and
//     PrerequisiteResult for the contract.
//
// Package fake holds a backend that lives in memory, for the tests of
// everything that uses a backend. It shows steps 1 and 2 and passes the
// suite of step 5. It models object identity and volume retention in memory.
// Real adapters also name objects on their backends and observe their state.
package backend

import (
	"context"
	"errors"
	"fmt"
)

// Backend is what prompt-jail asks of a backend. An adapter implements it
// for one backend.
//
// The doc comments below say what each operation does. The contract suite in
// package backendtest checks it, as far as a backend reports it.
//
// Every operation but Declaration takes a context and names a sandbox by
// its identifier. It refuses, and changes nothing, when the context is
// already done, cancelled or past its deadline, with an error that wraps
// the error of the context, and when the identifier is not valid, with an
// error that wraps ErrInvalidID; see ID. Start, Stop and Status wrap
// ErrNotFound when the backend has no sandbox with the identifier.
// Start, Stop and Delete must match the name and identifier as part of
// the change. They and Create must honor cancellation and deadlines while
// waiting for the backend.
// If the labels do not match, return ErrIdentityMismatch and change nothing.
// Delete wraps ErrNotFound only if both the sandbox and its volumes are
// absent. This distinguishes a retry with retained volumes from an unused ID.
//
// Return or wrap the errors specified here so errors.Is can identify
// them. For other failures, an adapter can provide a safe explanation
// through PublicDiagnostic. The lifecycle code keeps raw error messages
// private and adds recovery steps and local record details.
//
// A sandbox has two containers, and an operation can fail after it has
// dealt with only one of them. The operations therefore say what holds
// when they return nil, whatever state the sandbox was in before.
//
// The interface does not ask an adapter to be safe for use by several
// goroutines at once. A caller makes one call at a time per adapter instance.
// Separate processes may change different sandboxes concurrently. Adapters
// must isolate changes by identifier and allow concurrent status reads.
type Backend interface {
	// Declaration returns what the backend declares about itself: its name,
	// a description and its capabilities. It is valid, see
	// Declaration.Validate, and the same on every call. Return this local
	// information without contacting the backend, including during previews.
	Declaration() Declaration

	// Create creates the sandbox of the request and leaves it stopped. The
	// sandbox has the network that the package comment describes and its own
	// home volume (ADR 0008). Retaining that volume reserves the identifier.
	//
	// Create refuses what CheckRequest refuses, with an error that wraps
	// the one CheckRequest returns. It refuses an identifier that a sandbox
	// of the backend already has or that still has retained volumes, with
	// an error that wraps ErrExists. It leaves existing objects as they are.
	// A Create that refuses has created nothing.
	//
	// A Create that fails later, when it has built a part of the sandbox,
	// removes that part before it returns its error. When it cannot, the
	// error says what is left. What is left counts as a sandbox that the
	// backend has. Delete with the identifier, expected name and
	// RemoveVolumes removes it. Until then Create refuses the identifier
	// with ErrExists.
	Create(ctx context.Context, request SandboxRequest) error

	// Start makes the sandbox run. When it returns nil, the agent container
	// and the gateway both run. A sandbox that already runs keeps running.
	Start(ctx context.Context, id ID, expectedName SandboxName) error

	// Stop stops the sandbox. When it returns nil, neither the agent
	// container nor the gateway runs. A sandbox that is already stopped
	// stays stopped.
	Stop(ctx context.Context, id ID, expectedName SandboxName) error

	// Delete removes the sandbox, whether it runs or not. It keeps the
	// sandbox's volumes unless RemoveVolumes is set. When it returns nil,
	// nothing runs and Status reports ErrNotFound. With RemoveVolumes set,
	// the identifier is free for a new sandbox even if only volumes from
	// an earlier Delete remained when the call began.
	//
	// Before removing anything, verify the identifier and expected name
	// on each object, including retained volumes. A missing or mismatched
	// expected name returns ErrIdentityMismatch without removing anything.
	//
	// A failed Delete may leave parts of the sandbox. A retry removes the
	// remaining parts. If only matching volumes remain, a retry without
	// RemoveVolumes succeeds and leaves them in place. If neither sandbox
	// nor volumes exist, return ErrNotFound. A folder shared from the
	// workstation always stays as it is.
	Delete(ctx context.Context, id ID, expectedName SandboxName, options DeleteOptions) error

	// Status reports the state of the sandbox. It changes nothing.
	// Honor cancellation and deadlines during the check, including while
	// waiting for the backend. A public explanation can use PublicDiagnostic.
	Status(ctx context.Context, id ID) (Status, error)
}

// PublicDiagnostic lets an adapter explain a failure to the user.
// PublicMessage must exclude credentials, tokens and other private details.
type PublicDiagnostic interface {
	error
	PublicMessage() string
}

// DeleteOptions controls which storage is removed with a sandbox.
type DeleteOptions struct {
	// RemoveVolumes removes storage that belongs to the sandbox, such as its
	// home volume. Shared folders on the workstation are never removed.
	RemoveVolumes bool
}

// The errors that the operations of a Backend wrap. Test for them with
// errors.Is.
var (
	// ErrIdentityMismatch means the object's labels disagree with the request.
	ErrIdentityMismatch = errors.New("identity mismatch")
	// ErrNotFound means that the backend has no sandbox with the identifier,
	// and, when deleting, no volumes with that identifier either.
	ErrNotFound = errors.New("the backend has no sandbox with this identifier")
	// ErrExists means that the backend already has a sandbox with the
	// identifier or still has volumes with that identifier.
	ErrExists = errors.New("the backend already has a sandbox or retained volumes with this identifier")
	// ErrInvalidID means that an identifier is not valid; see ID.
	ErrInvalidID = errors.New("the identifier of a sandbox is 1 to 40 characters long, consists of the lowercase letters a to z, the digits 0 to 9 and hyphens, and neither starts nor ends with a hyphen")
)

// ID is the identifier of a sandbox: what prompt-jail and a backend call the
// sandbox when they speak to each other. prompt-jail generates a new identifier
// for every sandbox, independently of the name the user gives it.
//
// An identifier is 1 to 40 characters long. It consists of the lowercase
// letters a to z, the digits 0 to 9 and hyphens, and neither starts nor
// ends with a hyphen. Every adapter checks the identifier with Validate
// before it uses it.
//
// An adapter builds the names of the things it creates from the identifier,
// and hands them to the command or the API of the backend. The rule makes
// that safe as far as the characters go: an identifier holds none that a
// command line or a path gives a meaning to, and it can stand in a label of
// a host name, a part between two dots, of whose 63 characters it takes at
// most 40. The rest is for the adapter to keep:
//
//   - It never uses the bare identifier as a name: not for its backend and
//     not for a file or a folder on the workstation. Where a backend takes
//     a name or an ID of its own in the same place, an identifier such as
//     "7" or "3f9a1c0e" could be taken for another object, and Windows
//     gives file names such as "con" and "nul" a meaning. The adapter puts
//     a fixed word of its own before the identifier.
//   - It builds names so that two identifiers never give the same name:
//     the fixed word first, the identifier last, and no fixed word that is
//     the beginning of another one. With the identifier first, the
//     identifier "a" followed by the word "b-home" and the identifier
//     "a-b" followed by the word "home" would both give "a-b-home".
//   - It does not build every name this way. Some names must be shorter
//     than an identifier may be, such as the name of a Linux network
//     interface, which has at most 15 characters. And some give the hyphen
//     a meaning: systemd, which runs the services of a Linux system, takes
//     a group of services called "a-b" for a part of the group "a". For
//     such a name the adapter derives something else from the identifier,
//     such as a number that it keeps for the sandbox. What the two rules
//     above are for holds for that name as well: it is never taken for
//     another object, and no two sandboxes get the same one.
type ID string

// maxIDLength is the largest number of characters of an ID.
const maxIDLength = 40

// Validate returns nil when id is a valid identifier, and otherwise an error
// that wraps ErrInvalidID. The error quotes the identifier with its control
// characters escaped.
func (id ID) Validate() error {
	if !isName(string(id), maxIDLength) {
		return fmt.Errorf("invalid identifier %q: %w", string(id), ErrInvalidID)
	}
	return nil
}

// SandboxName is the name the user gives a sandbox. The same spelling is
// used on the command line, in the state store and in backend labels.
type SandboxName string

// Validate checks the spelling of a sandbox name.
func (name SandboxName) Validate() error {
	if !isName(string(name), maxIDLength) {
		return fmt.Errorf("invalid sandbox name %q: use 1 to 40 lowercase letters, digits or hyphens, with no hyphen at either end", name)
	}
	return nil
}

// isName reports whether s is 1 to max characters long, consists of the
// lowercase letters a to z, the digits 0 to 9 and hyphens, and neither
// starts nor ends with a hyphen.
func isName(s string, max int) bool {
	if s == "" || len(s) > max || s[0] == '-' || s[len(s)-1] == '-' {
		return false
	}
	for _, c := range []byte(s) {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

// SandboxRequest is what a backend is asked to create: a sandbox as
// prompt-jail wants it.
type SandboxRequest struct {
	// ID is the identifier of the sandbox.
	ID ID
	// Name is the name the user gave the sandbox. An empty name stands for
	// the identifier. Objects the backend creates for the sandbox, including
	// its volumes, carry the name and identifier labels. Use the identifier
	// for object names and lookups, as described in ID.
	Name SandboxName
	// SharedFolders are the folders on the workstation that the agent
	// container may see. A request with a shared folder needs the
	// capability CanShareFolders.
	SharedFolders []SharedFolder
}

// EffectiveName returns the label a backend uses for the sandbox name.
func (r SandboxRequest) EffectiveName() SandboxName {
	if r.Name == "" {
		return SandboxName(r.ID)
	}
	return r.Name
}

// SharedFolder is a folder on the workstation that the agent container may
// see.
//
// The folder is the user's. No operation of a backend changes it or what
// is in it, including permission bits. Programs in the agent container
// can change the folder or its contents only when it is writable.
//
// The interface does not say yet which paths a backend accepts; the issue
// that lets a user share a folder (#30) does.
type SharedFolder struct {
	// WorkstationPath is the path of the folder on the workstation.
	WorkstationPath string
	// AgentContainerPath is the path under which the agent container sees
	// the folder.
	AgentContainerPath string
	// Writable says whether the agent container may change the folder. A
	// shared folder is read-only unless it is marked writable.
	Writable bool
}

// Status is what a backend reports about a sandbox.
//
// An adapter fills it from what its backend lets it see, not from what it
// meant to build or was asked for, so that a difference between the two
// can be found.
type Status struct {
	// ID and Name are the identity labels of the sandbox on the backend.
	ID   ID
	Name SandboxName
	// Running is false when neither the agent container nor the gateway
	// runs, and true otherwise: also when only one of the two runs, because
	// a sandbox of which a part still runs must not pass for a stopped one.
	Running bool
	// Network is how the backend connected the two containers of the
	// sandbox.
	Network Network
	// SharedFolders are the folders on the workstation that the agent
	// container sees. The adapter reads them from its backend, like the
	// rest of Status; it does not hand back what the request said, and it
	// needs no copy of the request for that. They stand in any order.
	//
	// An adapter may have to give its backend a path in another form than
	// the request has it in: a backend that runs Linux on a Windows
	// workstation, for example, takes the folder C:\Users\dev\project
	// under another path. Such an adapter turns what the backend shows back
	// by the rule by which it changed the path, and changes nothing else.
	// A folder that the rule does not fit is reported as the backend shows
	// it.
	SharedFolders []SharedFolder
}
