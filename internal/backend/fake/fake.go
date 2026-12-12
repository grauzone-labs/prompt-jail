// Package fake is a backend that lives in memory, for tests.
//
// It keeps the rules of the backend interface, and the contract suite in
// package backendtest checks that it does. So the tests of everything that
// uses a backend can run against it, in milliseconds and on a machine that
// has none of the real backends.
//
// It runs nothing and isolates nothing: a sandbox of this backend is an
// entry in a map, and it is gone when the process ends. The package is for
// tests only. The prompt-jail program must not contain it, and a test in
// test/e2e fails if its build for Linux or for Windows does.
package fake

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
)

// Backend is a backend that lives in memory. It is safe for use by several
// goroutines at once, so that tests can run side by side. The interface
// does not ask that of an adapter: code that is written against the fake
// backend must not count on it.
type Backend struct {
	declaration backend.Declaration

	// mu guards sandboxes and volumes.
	mu        sync.Mutex
	sandboxes map[backend.ID]*sandbox
	volumes   map[backend.ID]backend.SandboxName
}

// sandbox is what the fake backend keeps of a sandbox.
type sandbox struct {
	name          backend.SandboxName
	running       bool
	sharedFolders []backend.SharedFolder
}

// New returns a backend called name that declares the given capabilities.
// With backend.CanShareFolders it stands for a backend on the workstation,
// such as Podman; without, for a backend on another machine, such as
// Proxmox.
func New(name string, capabilities ...backend.Capability) *Backend {
	return &Backend{
		declaration: backend.Declaration{
			Name:         name,
			Description:  "A backend in memory, for tests",
			Capabilities: slices.Clone(capabilities),
		},
		sandboxes: map[backend.ID]*sandbox{},
		volumes:   map[backend.ID]backend.SandboxName{},
	}
}

// Declaration returns the name and the capabilities that New was given,
// and a description that is always the same.
func (b *Backend) Declaration() backend.Declaration {
	declared := b.declaration
	declared.Capabilities = slices.Clone(declared.Capabilities)
	return declared
}

// Create remembers the sandbox as a stopped one.
func (b *Backend) Create(ctx context.Context, request backend.SandboxRequest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := backend.CheckRequest(b.declaration, request); err != nil {
		return fmt.Errorf("create sandbox: %w", err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, taken := b.volumes[request.ID]; taken {
		return fmt.Errorf("create sandbox %q: %w", request.ID, backend.ErrExists)
	}
	name := request.EffectiveName()
	b.sandboxes[request.ID] = &sandbox{name: name, sharedFolders: slices.Clone(request.SharedFolders)}
	b.volumes[request.ID] = name
	return nil
}

// Start marks the sandbox as running.
func (b *Backend) Start(ctx context.Context, id backend.ID, expected backend.SandboxName) error {
	return b.with(ctx, id, &expected, "start", func(s *sandbox) { s.running = true })
}

// Stop marks the sandbox as stopped.
func (b *Backend) Stop(ctx context.Context, id backend.ID, expected backend.SandboxName) error {
	return b.with(ctx, id, &expected, "stop", func(s *sandbox) { s.running = false })
}

// Delete forgets the sandbox and, when requested, its volumes.
func (b *Backend) Delete(ctx context.Context, id backend.ID, expected backend.SandboxName, options backend.DeleteOptions) error {
	return b.withLock(ctx, id, "delete", func() error {
		current, present := b.sandboxes[id]
		volumeName, hasVolumes := b.volumes[id]
		if !present && !hasVolumes {
			return fmt.Errorf("delete sandbox %q: %w", id, backend.ErrNotFound)
		}
		if expected == "" || (present && current.name != expected) || (hasVolumes && volumeName != expected) {
			return backend.ErrIdentityMismatch
		}
		delete(b.sandboxes, id)
		if options.RemoveVolumes {
			delete(b.volumes, id)
		}
		return nil
	})
}

// VolumeName reports the sandbox name on the simulated volume of an ID.
func (b *Backend) VolumeName(id backend.ID) (backend.SandboxName, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	name, found := b.volumes[id]
	return name, found
}

// Status reports whether the sandbox runs, the shared folders it was
// created with, and always the one network the interface asks for.
func (b *Backend) Status(ctx context.Context, id backend.ID) (backend.Status, error) {
	var status backend.Status
	err := b.with(ctx, id, nil, "read the status of", func(s *sandbox) {
		status = backend.Status{
			ID:      id,
			Name:    s.name,
			Running: s.running,
			Network: backend.Network{
				AgentContainerPeers: []backend.Peer{backend.PeerGateway},
				Outbound:            []backend.Peer{backend.PeerGateway},
			},
			SharedFolders: slices.Clone(s.sharedFolders),
		}
	})
	return status, err
}

// with runs the operation on an existing sandbox under the lock.
// operation names the action in error messages.
func (b *Backend) with(ctx context.Context, id backend.ID, expected *backend.SandboxName, operation string, do func(*sandbox)) error {
	return b.withLock(ctx, id, operation, func() error {
		found, ok := b.sandboxes[id]
		if !ok {
			return fmt.Errorf("%s sandbox %q: %w", operation, id, backend.ErrNotFound)
		}
		if expected != nil && found.name != *expected {
			return backend.ErrIdentityMismatch
		}
		do(found)
		return nil
	})
}

// withLock validates the request and locks both maps. Each operation decides
// whether it needs the sandbox itself or can act on its retained volumes.
func (b *Backend) withLock(ctx context.Context, id backend.ID, operation string, do func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := id.Validate(); err != nil {
		return fmt.Errorf("%s sandbox: %w", operation, err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return do()
}
