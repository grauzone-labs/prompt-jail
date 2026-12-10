package fake_test

import (
	"errors"
	"sync"
	"testing"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
	"github.com/grauzone-labs/prompt-jail/internal/backend/backendtest"
	"github.com/grauzone-labs/prompt-jail/internal/backend/fake"
)

// The fake backend passes the contract suite in both forms a backend comes
// in: with shared folders, like a backend on the workstation, and without,
// like Proxmox.
func TestFakeBackendPassesTheContractSuite(t *testing.T) {
	for name, capabilities := range map[string][]backend.Capability{
		"with shared folders":    {backend.CanShareFolders},
		"without shared folders": nil,
	} {
		t.Run(name, func(t *testing.T) {
			backendtest.Run(t, func(t *testing.T) backend.Backend {
				return fake.New("fake", capabilities...)
			})
		})
	}
}

// Several goroutines may use one fake backend. When they all ask for the
// same identifier, one of them creates the sandbox and every other is told
// that the identifier is taken.
func TestFakeBackendCreatesASandboxOnceWhenManyAskForItAtOnce(t *testing.T) {
	const askers = 64
	b := fake.New("fake")
	results := make([]error, askers)
	var all sync.WaitGroup
	for i := range askers {
		all.Go(func() {
			results[i] = b.Create(t.Context(), backend.SandboxRequest{ID: "demo"})
		})
	}
	all.Wait()

	created := 0
	for _, err := range results {
		switch {
		case err == nil:
			created++
		case !errors.Is(err, backend.ErrExists):
			t.Errorf("Create: error %v, want nil or one that wraps ErrExists", err)
		}
	}
	if created != 1 {
		t.Errorf("%d of %d goroutines created the sandbox, want 1", created, askers)
	}
}

// What the fake backend hands out and what it was given are copies: a
// caller that changes them does not change the backend.
func TestFakeBackendKeepsItsOwnCopyOfWhatItIsGivenAndHandsOut(t *testing.T) {
	capabilities := []backend.Capability{backend.CanShareFolders}
	b := fake.New("fake", capabilities...)
	folders := []backend.SharedFolder{{WorkstationPath: "/home/dev/project", AgentContainerPath: "/workspace"}}
	if err := b.Create(t.Context(), backend.SandboxRequest{ID: "demo", SharedFolders: folders}); err != nil {
		t.Fatal(err)
	}

	capabilities[0] = "time-travel"
	b.Declaration().Capabilities[0] = "time-travel"
	folders[0].Writable = true
	status, err := b.Status(t.Context(), "demo")
	if err != nil {
		t.Fatal(err)
	}
	status.SharedFolders[0].Writable = true

	if declared := b.Declaration(); !declared.Has(backend.CanShareFolders) {
		t.Errorf("the backend declares %q after a caller changed its copy, want shared-folders", declared.Capabilities)
	}
	if status, err := b.Status(t.Context(), "demo"); err != nil || status.SharedFolders[0].Writable {
		t.Errorf("Status = %+v, %v after a caller changed its copies, want the shared folder read-only", status, err)
	}
}
