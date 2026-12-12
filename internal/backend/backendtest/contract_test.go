package backendtest

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
	"github.com/grauzone-labs/prompt-jail/internal/backend/fake"
)

// A suite that passes proves little until it is shown to fail. Each
// deviation below is a backend that breaks one rule of the contract: the
// fake backend with some of its operations replaced. The suite must name
// the rule.
type deviation struct {
	// does says what the backend does wrong.
	does string
	// breaks is the rule the suite must report.
	breaks string
	// withoutSharedFolders builds the backend on a fake backend that does
	// not declare shared folders, like Proxmox.
	withoutSharedFolders bool
	// deviate returns the backend, built on a new fake backend.
	deviate func(conforming *fake.Backend) backend.Backend
}

// backend returns a new backend with the deviation.
func (d deviation) backend() backend.Backend {
	if d.withoutSharedFolders {
		return d.deviate(fake.New("fake"))
	}
	return d.deviate(conforming())
}

var errRefused = errors.New("refused")

var deviations = []deviation{
	{
		does:   "starts a sandbox by identifier alone",
		breaks: "Start and Stop refuse a different sandbox name without changing the sandbox",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, start: func(ctx context.Context, id backend.ID) error {
				return b.Start(ctx, id, scenarioName(id))
			}}
		},
	},
	{
		does:   "reports the same name for every sandbox",
		breaks: "Status reports each sandbox's name and identifier",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, status: func(ctx context.Context, id backend.ID) (backend.Status, error) {
				status, err := b.Status(ctx, id)
				status.Name = "contract-sandbox"
				return status, err
			}}
		},
	},
	{
		does:   "reports the wrong identifier for every sandbox",
		breaks: "Status reports each sandbox's name and identifier",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, status: func(ctx context.Context, id backend.ID) (backend.Status, error) {
				status, err := b.Status(ctx, id)
				status.ID = "wrong-id"
				return status, err
			}}
		},
	},
	{
		does:   "reports ErrNotFound on a matching delete retry while volumes remain",
		breaks: "Delete keeps volumes by default, and removing them frees the identifier",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, delete: func(ctx context.Context, id backend.ID, expected backend.SandboxName, options backend.DeleteOptions) error {
				if !options.RemoveVolumes {
					if name, retained := b.VolumeName(id); retained && name == expected {
						if _, err := b.Status(ctx, id); errors.Is(err, backend.ErrNotFound) {
							return backend.ErrNotFound
						}
					}
				}
				return b.Delete(ctx, id, expected, options)
			}}
		},
	},
	{
		does:   "ignores the name only when deleting retained volumes",
		breaks: "Delete keeps volumes by default, and removing them frees the identifier",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, delete: func(ctx context.Context, id backend.ID, expected backend.SandboxName, options backend.DeleteOptions) error {
				if _, err := b.Status(ctx, id); options.RemoveVolumes && errors.Is(err, backend.ErrNotFound) {
					if name, retained := b.VolumeName(id); retained {
						expected = name
					}
				}
				return b.Delete(ctx, id, expected, options)
			}}
		},
	},
	{
		does:   "removes volumes on every Delete regardless of the requested options",
		breaks: "Delete keeps volumes by default, and removing them frees the identifier",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, delete: func(ctx context.Context, id backend.ID, expected backend.SandboxName, options backend.DeleteOptions) error {
				options.RemoveVolumes = true
				return b.Delete(ctx, id, expected, options)
			}}
		},
	},
	{
		does:   "stops a sandbox during Status with a cancelled context",
		breaks: "an operation whose context is done, cancelled or past its deadline fails with the error of the context and changes nothing",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, status: func(ctx context.Context, id backend.ID) (backend.Status, error) {
				if err := ctx.Err(); errors.Is(err, context.Canceled) {
					_ = b.Stop(context.WithoutCancel(ctx), id, scenarioName(id))
					return backend.Status{}, err
				}
				return b.Status(ctx, id)
			}}
		},
	},
	{
		does:   "stops both sandboxes if both share folders",
		breaks: "a backend that declares shared folders creates a sandbox with them and reports each as asked, read-only unless marked writable, and no folder for a sandbox without them",
		deviate: func(b *fake.Backend) backend.Backend {
			var sharing []backend.ID
			return deviant{
				Backend: b,
				create: func(ctx context.Context, request backend.SandboxRequest) error {
					if len(request.SharedFolders) != 0 {
						sharing = append(sharing, request.ID)
					}
					return b.Create(ctx, request)
				},
				stop: func(ctx context.Context, id backend.ID) error {
					if len(sharing) == 2 && slices.Contains(sharing, id) {
						for _, other := range sharing {
							_ = b.Stop(ctx, other, scenarioName(other))
						}
					}
					return b.Stop(ctx, id, scenarioName(id))
				},
			}
		},
	},
	{
		does:                 "returns a nil pointer as a missing capability error",
		breaks:               "a backend that does not declare shared folders fails with a MissingCapabilityError for a request with a shared folder, and creates nothing",
		withoutSharedFolders: true,
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, create: func(ctx context.Context, request backend.SandboxRequest) error {
				if len(request.SharedFolders) != 0 {
					return (*backend.MissingCapabilityError)(nil)
				}
				return b.Create(ctx, request)
			}}
		},
	},
	{
		does:   "starts a sandbox when it creates it",
		breaks: "a created sandbox exists and does not run",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, create: func(ctx context.Context, request backend.SandboxRequest) error {
				if err := b.Create(ctx, request); err != nil {
					return err
				}
				return b.Start(ctx, request.ID, scenarioName(request.ID))
			}}
		},
	},
	{
		does:   "reports that it started a sandbox and starts nothing",
		breaks: "Start makes a sandbox run, Stop stops it, and it can be started again",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, start: func(ctx context.Context, id backend.ID) error {
				_, err := b.Status(ctx, id)
				return err
			}}
		},
	},
	{
		does:   "reports that it stopped a sandbox and stops nothing",
		breaks: "Start makes a sandbox run, Stop stops it, and it can be started again",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, stop: func(ctx context.Context, id backend.ID) error {
				_, err := b.Status(ctx, id)
				return err
			}}
		},
	},
	{
		does:   "cannot start a sandbox that was stopped",
		breaks: "Start makes a sandbox run, Stop stops it, and it can be started again",
		deviate: func(b *fake.Backend) backend.Backend {
			var stopped sync.Map
			return deviant{
				Backend: b,
				stop: func(ctx context.Context, id backend.ID) error {
					stopped.Store(id, true)
					return b.Stop(ctx, id, scenarioName(id))
				},
				start: func(ctx context.Context, id backend.ID) error {
					if _, was := stopped.Load(id); was {
						return errRefused
					}
					return b.Start(ctx, id, scenarioName(id))
				},
			}
		},
	},
	{
		does:   "refuses to start a sandbox that runs",
		breaks: "Start of a running sandbox and Stop of a stopped sandbox succeed and change nothing",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, start: func(ctx context.Context, id backend.ID) error {
				if status, err := b.Status(ctx, id); err == nil && status.Running {
					return errRefused
				}
				return b.Start(ctx, id, scenarioName(id))
			}}
		},
	},
	{
		does:   "refuses to stop a sandbox that is stopped",
		breaks: "Start of a running sandbox and Stop of a stopped sandbox succeed and change nothing",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, stop: func(ctx context.Context, id backend.ID) error {
				if status, err := b.Status(ctx, id); err == nil && !status.Running {
					return errRefused
				}
				return b.Stop(ctx, id, scenarioName(id))
			}}
		},
	},
	{
		does:   "stops a sandbox that is started a second time",
		breaks: "Start of a running sandbox and Stop of a stopped sandbox succeed and change nothing",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, start: func(ctx context.Context, id backend.ID) error {
				if status, err := b.Status(ctx, id); err == nil && status.Running {
					return b.Stop(ctx, id, scenarioName(id))
				}
				return b.Start(ctx, id, scenarioName(id))
			}}
		},
	},
	{
		does:   "reports that it deleted a sandbox and deletes nothing",
		breaks: deleteEverythingRule,
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, delete: func(ctx context.Context, id backend.ID, _ backend.SandboxName, _ backend.DeleteOptions) error {
				_, err := b.Status(ctx, id)
				return err
			}}
		},
	},
	{
		does:   "refuses to delete a sandbox that runs",
		breaks: deleteEverythingRule,
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, delete: func(ctx context.Context, id backend.ID, expected backend.SandboxName, options backend.DeleteOptions) error {
				if status, err := b.Status(ctx, id); err == nil && status.Running {
					return errRefused
				}
				return b.Delete(ctx, id, expected, options)
			}}
		},
	},
	{
		does:   "keeps the identifier of a deleted sandbox taken",
		breaks: deleteEverythingRule,
		deviate: func(b *fake.Backend) backend.Backend {
			var deleted sync.Map
			return deviant{
				Backend: b,
				delete: func(ctx context.Context, id backend.ID, expected backend.SandboxName, options backend.DeleteOptions) error {
					deleted.Store(id, true)
					return b.Delete(ctx, id, expected, options)
				},
				create: func(ctx context.Context, request backend.SandboxRequest) error {
					if _, was := deleted.Load(request.ID); was {
						return backend.ErrExists
					}
					return b.Create(ctx, request)
				},
			}
		},
	},
	{
		does:   "reports that it started a sandbox it does not have",
		breaks: "Start, Stop, Delete and Status fail with ErrNotFound for a sandbox the backend does not have",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, start: func(ctx context.Context, id backend.ID) error {
				return ignore(b.Start(ctx, id, scenarioName(id)), backend.ErrNotFound)
			}}
		},
	},
	{
		does:   "reports that it deleted a sandbox it does not have",
		breaks: "Start, Stop, Delete and Status fail with ErrNotFound for a sandbox the backend does not have",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, delete: func(ctx context.Context, id backend.ID, expected backend.SandboxName, options backend.DeleteOptions) error {
				return ignore(b.Delete(ctx, id, expected, options), backend.ErrNotFound)
			}}
		},
	},
	{
		does:   "reports the status of a sandbox it does not have",
		breaks: "Start, Stop, Delete and Status fail with ErrNotFound for a sandbox the backend does not have",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, status: func(ctx context.Context, id backend.ID) (backend.Status, error) {
				status, err := b.Status(ctx, id)
				return status, ignore(err, backend.ErrNotFound)
			}}
		},
	},
	{
		does:   "fails with an error of its own for a sandbox it does not have",
		breaks: "Start, Stop, Delete and Status fail with ErrNotFound for a sandbox the backend does not have",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, stop: func(ctx context.Context, id backend.ID) error {
				err := b.Stop(ctx, id, scenarioName(id))
				if errors.Is(err, backend.ErrNotFound) {
					return errRefused
				}
				return err
			}}
		},
	},
	{
		does:   "replaces the sandbox that has an identifier",
		breaks: "Create fails with ErrExists for an identifier that is taken, and leaves the sandbox that has it as it is",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, create: func(ctx context.Context, request backend.SandboxRequest) error {
				if err := b.Delete(ctx, request.ID, request.EffectiveName(), backend.DeleteOptions{RemoveVolumes: true}); err != nil && !errors.Is(err, backend.ErrNotFound) {
					return err
				}
				return b.Create(ctx, request)
			}}
		},
	},
	{
		does:   "refuses an identifier that is taken with an error of its own",
		breaks: "Create fails with ErrExists for an identifier that is taken, and leaves the sandbox that has it as it is",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, create: func(ctx context.Context, request backend.SandboxRequest) error {
				err := b.Create(ctx, request)
				if errors.Is(err, backend.ErrExists) {
					return errRefused
				}
				return err
			}}
		},
	},
	{
		does:   "stops the sandbox that has an identifier before it refuses the identifier",
		breaks: "Create fails with ErrExists for an identifier that is taken, and leaves the sandbox that has it as it is",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, create: func(ctx context.Context, request backend.SandboxRequest) error {
				err := b.Create(ctx, request)
				if errors.Is(err, backend.ErrExists) {
					_ = b.Stop(ctx, request.ID, scenarioName(request.ID))
				}
				return err
			}}
		},
	},
	{
		does:   "starts every sandbox when it starts one",
		breaks: "an operation on one sandbox leaves every other sandbox as it is, also one whose identifier is much the same",
		deviate: func(b *fake.Backend) backend.Backend {
			all := &created{}
			return deviant{Backend: b, create: all.record(b), start: func(ctx context.Context, id backend.ID) error {
				for _, each := range all.ids() {
					_ = b.Start(ctx, each, scenarioName(each))
				}
				return b.Start(ctx, id, scenarioName(id))
			}}
		},
	},
	{
		does:   "deletes every sandbox when it deletes one",
		breaks: "an operation on one sandbox leaves every other sandbox as it is, also one whose identifier is much the same",
		deviate: func(b *fake.Backend) backend.Backend {
			all := &created{}
			return deviant{Backend: b, create: all.record(b), delete: func(ctx context.Context, id backend.ID, expected backend.SandboxName, options backend.DeleteOptions) error {
				err := b.Delete(ctx, id, expected, options)
				for _, each := range all.ids() {
					_ = b.Delete(ctx, each, scenarioName(each), backend.DeleteOptions{RemoveVolumes: true})
				}
				return err
			}}
		},
	},
	{
		does:   "creates a sandbox under an identifier that is not valid",
		breaks: "every operation fails with ErrInvalidID for an identifier that is not valid, and Create accepts one of 40 characters",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, create: func(ctx context.Context, request backend.SandboxRequest) error {
				return ignore(b.Create(ctx, request), backend.ErrInvalidID)
			}}
		},
	},
	{
		does:   "takes an identifier that is not valid for a sandbox it does not have",
		breaks: "every operation fails with ErrInvalidID for an identifier that is not valid, and Create accepts one of 40 characters",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, status: func(ctx context.Context, id backend.ID) (backend.Status, error) {
				status, err := b.Status(ctx, id)
				if errors.Is(err, backend.ErrInvalidID) {
					err = backend.ErrNotFound
				}
				return status, err
			}}
		},
	},
	{
		does:   "refuses an identifier of 40 characters",
		breaks: "every operation fails with ErrInvalidID for an identifier that is not valid, and Create accepts one of 40 characters",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, create: func(ctx context.Context, request backend.SandboxRequest) error {
				if len(request.ID) == 40 {
					return backend.ErrInvalidID
				}
				return b.Create(ctx, request)
			}}
		},
	},
	{
		does:   "creates a sandbox although its context is cancelled",
		breaks: "an operation whose context is done, cancelled or past its deadline fails with the error of the context and changes nothing",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, create: func(ctx context.Context, request backend.SandboxRequest) error {
				return b.Create(context.WithoutCancel(ctx), request)
			}}
		},
	},
	{
		does:   "stops a sandbox although its context is cancelled",
		breaks: "an operation whose context is done, cancelled or past its deadline fails with the error of the context and changes nothing",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, stop: func(ctx context.Context, id backend.ID) error {
				if ctx.Err() == nil {
					return b.Stop(ctx, id, scenarioName(id))
				}
				_ = b.Stop(context.WithoutCancel(ctx), id, scenarioName(id))
				return ctx.Err()
			}}
		},
	},
	{
		does:   "stops a sandbox although the deadline of its context has passed",
		breaks: "an operation whose context is done, cancelled or past its deadline fails with the error of the context and changes nothing",
		deviate: func(b *fake.Backend) backend.Backend {
			// It asks whether the context was cancelled, and takes a
			// context past its deadline for a live one.
			return deviant{Backend: b, stop: func(ctx context.Context, id backend.ID) error {
				if errors.Is(ctx.Err(), context.DeadlineExceeded) {
					return b.Stop(context.WithoutCancel(ctx), id, scenarioName(id))
				}
				return b.Stop(ctx, id, scenarioName(id))
			}}
		},
	},
	{
		does:   "fails with an error of its own when its context is cancelled",
		breaks: "an operation whose context is done, cancelled or past its deadline fails with the error of the context and changes nothing",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, status: func(ctx context.Context, id backend.ID) (backend.Status, error) {
				if ctx.Err() != nil {
					return backend.Status{}, errRefused
				}
				return b.Status(ctx, id)
			}}
		},
	},
	{
		does:   "has a name with an uppercase letter",
		breaks: "the declaration is valid and never changes",
		deviate: declaring(func(d backend.Declaration, call int64) backend.Declaration {
			d.Name = "Fake"
			return d
		}),
	},
	{
		does:   "has no name",
		breaks: "the declaration is valid and never changes",
		deviate: declaring(func(d backend.Declaration, call int64) backend.Declaration {
			d.Name = ""
			return d
		}),
	},
	{
		does:   "has a description that steers the terminal",
		breaks: "the declaration is valid and never changes",
		deviate: declaring(func(d backend.Declaration, call int64) backend.Declaration {
			d.Description = "A backend\x1b[2J"
			return d
		}),
	},
	{
		does:   "declares a capability that prompt-jail does not know",
		breaks: "the declaration is valid and never changes",
		deviate: declaring(func(d backend.Declaration, call int64) backend.Declaration {
			d.Capabilities = append(d.Capabilities, "time-travel")
			return d
		}),
	},
	{
		does:   "declares a capability twice",
		breaks: "the declaration is valid and never changes",
		deviate: declaring(func(d backend.Declaration, call int64) backend.Declaration {
			d.Capabilities = []backend.Capability{backend.CanShareFolders, backend.CanShareFolders}
			return d
		}),
	},
	{
		does:   "changes its name",
		breaks: "the declaration is valid and never changes",
		deviate: declaring(func(d backend.Declaration, call int64) backend.Declaration {
			d.Name = fmt.Sprintf("fake-%d", call)
			return d
		}),
	},
	{
		does:   "declares a capability on every second call only",
		breaks: "the declaration is valid and never changes",
		deviate: declaring(func(d backend.Declaration, call int64) backend.Declaration {
			if call%2 == 0 {
				d.Capabilities = nil
			}
			return d
		}),
	},
	{
		does:   "declares shared folders only until it has created a sandbox",
		breaks: "the declaration is valid and never changes",
		deviate: func(b *fake.Backend) backend.Backend {
			var created atomic.Bool
			return deviant{
				Backend: b,
				create: func(ctx context.Context, request backend.SandboxRequest) error {
					created.Store(true)
					return b.Create(ctx, request)
				},
				declaration: func() backend.Declaration {
					declared := b.Declaration()
					if created.Load() {
						declared.Capabilities = nil
					}
					return declared
				},
			}
		},
	},
	{
		does:   "puts the agent container on a network with a route out",
		breaks: "the backend reports for each of two sandboxes that the agent container's only network peer is its gateway, and that the gateway is also on an outbound network",
		deviate: withNetwork(func(backend.Status) backend.Network {
			return backend.Network{
				AgentContainerPeers: []backend.Peer{backend.PeerGateway},
				Outbound:            []backend.Peer{backend.PeerGateway, backend.PeerAgentContainer},
			}
		}),
	},
	{
		does:   "lets something outside the sandbox share a network with the agent container",
		breaks: "the backend reports for each of two sandboxes that the agent container's only network peer is its gateway, and that the gateway is also on an outbound network",
		deviate: withNetwork(func(backend.Status) backend.Network {
			return backend.Network{
				AgentContainerPeers: []backend.Peer{backend.PeerGateway, backend.PeerForeign},
				Outbound:            []backend.Peer{backend.PeerGateway},
			}
		}),
	},
	{
		does:   "gives the agent container no gateway",
		breaks: "the backend reports for each of two sandboxes that the agent container's only network peer is its gateway, and that the gateway is also on an outbound network",
		deviate: withNetwork(func(backend.Status) backend.Network {
			return backend.Network{Outbound: []backend.Peer{backend.PeerGateway}}
		}),
	},
	{
		does:   "leaves the gateway without an outbound network",
		breaks: "the backend reports for each of two sandboxes that the agent container's only network peer is its gateway, and that the gateway is also on an outbound network",
		deviate: withNetwork(func(backend.Status) backend.Network {
			return backend.Network{AgentContainerPeers: []backend.Peer{backend.PeerGateway}}
		}),
	},
	{
		does:    "reports no network",
		breaks:  "the backend reports for each of two sandboxes that the agent container's only network peer is its gateway, and that the gateway is also on an outbound network",
		deviate: withNetwork(func(backend.Status) backend.Network { return backend.Network{} }),
	},
	{
		does:   "gives the agent container a route out once the sandbox runs",
		breaks: "the backend reports for each of two sandboxes that the agent container's only network peer is its gateway, and that the gateway is also on an outbound network",
		deviate: withNetwork(func(status backend.Status) backend.Network {
			if status.Running {
				status.Network.Outbound = append(status.Network.Outbound, backend.PeerAgentContainer)
			}
			return status.Network
		}),
	},
	{
		does:   "puts every sandbox on one internal network",
		breaks: "the backend reports for each of two sandboxes that the agent container's only network peer is its gateway, and that the gateway is also on an outbound network",
		deviate: func(b *fake.Backend) backend.Backend {
			all := &created{}
			return deviant{Backend: b, create: all.record(b), status: func(ctx context.Context, id backend.ID) (backend.Status, error) {
				status, err := b.Status(ctx, id)
				if err != nil {
					return status, err
				}
				// The gateway of every other sandbox is on the network too.
				for _, each := range all.ids() {
					if _, err := b.Status(ctx, each); each != id && err == nil {
						status.Network.AgentContainerPeers = []backend.Peer{backend.PeerGateway, backend.PeerForeign}
					}
				}
				return status, nil
			}}
		},
	},
	{
		does:   "gives the agent container a route out from its second start on",
		breaks: "the backend reports for each of two sandboxes that the agent container's only network peer is its gateway, and that the gateway is also on an outbound network",
		deviate: func(b *fake.Backend) backend.Backend {
			var starts sync.Map // how often each sandbox was started
			return deviant{
				Backend: b,
				start: func(ctx context.Context, id backend.ID) error {
					err := b.Start(ctx, id, scenarioName(id))
					if err == nil {
						count, _ := starts.LoadOrStore(id, new(atomic.Int64))
						count.(*atomic.Int64).Add(1)
					}
					return err
				},
				status: func(ctx context.Context, id backend.ID) (backend.Status, error) {
					status, err := b.Status(ctx, id)
					if count, started := starts.Load(id); err == nil && started && count.(*atomic.Int64).Load() > 1 {
						status.Network.Outbound = append(status.Network.Outbound, backend.PeerAgentContainer)
					}
					return status, err
				},
			}
		},
	},
	{
		does:   "puts a sandbox with a shared folder on a network with other containers",
		breaks: "a backend that declares shared folders creates a sandbox with them and reports each as asked, read-only unless marked writable, and no folder for a sandbox without them",
		deviate: withNetwork(func(status backend.Status) backend.Network {
			if len(status.SharedFolders) > 0 {
				status.Network.AgentContainerPeers = append(status.Network.AgentContainerPeers, backend.PeerForeign)
			}
			return status.Network
		}),
	},
	{
		does:   "takes only the first 20 characters of an identifier",
		breaks: "an operation on one sandbox leaves every other sandbox as it is, also one whose identifier is much the same",
		deviate: renaming(func(id backend.ID) backend.ID {
			if len(id) > 20 {
				return id[:20]
			}
			return id
		}),
	},
	{
		does:   "takes only the last 20 characters of an identifier",
		breaks: "an operation on one sandbox leaves every other sandbox as it is, also one whose identifier is much the same",
		deviate: renaming(func(id backend.ID) backend.ID {
			if len(id) > 20 {
				return id[len(id)-20:]
			}
			return id
		}),
	},
	{
		does:   "takes an identifier without its hyphens",
		breaks: "an operation on one sandbox leaves every other sandbox as it is, also one whose identifier is much the same",
		deviate: renaming(func(id backend.ID) backend.ID {
			return backend.ID(strings.ReplaceAll(string(id), "-", ""))
		}),
	},
	{
		does:   "deletes every sandbox whose identifier begins with the given one",
		breaks: "an operation on one sandbox leaves every other sandbox as it is, also one whose identifier is much the same",
		deviate: func(b *fake.Backend) backend.Backend {
			all := &created{}
			return deviant{Backend: b, create: all.record(b), delete: func(ctx context.Context, id backend.ID, expected backend.SandboxName, options backend.DeleteOptions) error {
				err := b.Delete(ctx, id, expected, options)
				for _, each := range all.ids() {
					if each != id && strings.HasPrefix(string(each), string(id)) {
						_ = b.Delete(ctx, each, scenarioName(each), backend.DeleteOptions{RemoveVolumes: true})
					}
				}
				return err
			}}
		},
	},
	{
		does:   "stops every sandbox whose identifier differs from the given one in its last character only",
		breaks: "an operation on one sandbox leaves every other sandbox as it is, also one whose identifier is much the same",
		deviate: func(b *fake.Backend) backend.Backend {
			all := &created{}
			return deviant{Backend: b, create: all.record(b), stop: func(ctx context.Context, id backend.ID) error {
				err := b.Stop(ctx, id, scenarioName(id))
				for _, each := range all.ids() {
					if each != id && len(each) == len(id) && each[:len(each)-1] == id[:len(id)-1] {
						_ = b.Stop(ctx, each, scenarioName(each))
					}
				}
				return err
			}}
		},
	},
	{
		does:   "refuses an identifier that is taken and gives its sandbox the shared folders of the refused request",
		breaks: "Create fails with ErrExists for an identifier that is taken, and leaves the sandbox that has it as it is",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, create: func(ctx context.Context, request backend.SandboxRequest) error {
				err := b.Create(ctx, request)
				if !errors.Is(err, backend.ErrExists) {
					return err
				}
				// Replace the sandbox by one with the request's folders,
				// in the state the old one was in.
				was, statusErr := b.Status(ctx, request.ID)
				if statusErr != nil {
					return statusErr
				}
				_ = b.Delete(ctx, request.ID, request.EffectiveName(), backend.DeleteOptions{RemoveVolumes: true})
				_ = b.Create(ctx, request)
				if was.Running {
					_ = b.Start(ctx, request.ID, scenarioName(request.ID))
				}
				return err
			}}
		},
	},
	{
		does:   "brings a sandbox back running under the identifier of a deleted one that ran",
		breaks: deleteEverythingRule,
		deviate: func(b *fake.Backend) backend.Backend {
			var ran sync.Map // the identifiers of sandboxes that ran when they were deleted
			return deviant{
				Backend: b,
				delete: func(ctx context.Context, id backend.ID, expected backend.SandboxName, options backend.DeleteOptions) error {
					if status, err := b.Status(ctx, id); err == nil && status.Running {
						ran.Store(id, true)
					}
					return b.Delete(ctx, id, expected, options)
				},
				create: func(ctx context.Context, request backend.SandboxRequest) error {
					if err := b.Create(ctx, request); err != nil {
						return err
					}
					if _, did := ran.Load(request.ID); did {
						return b.Start(ctx, request.ID, scenarioName(request.ID))
					}
					return nil
				},
			}
		},
	},
	{
		does:   "gives a new sandbox the shared folders of the deleted one that had its identifier",
		breaks: deleteEverythingRule,
		deviate: func(b *fake.Backend) backend.Backend {
			var kept sync.Map // the shared folders of deleted sandboxes, by identifier
			return deviant{
				Backend: b,
				delete: func(ctx context.Context, id backend.ID, expected backend.SandboxName, options backend.DeleteOptions) error {
					if status, err := b.Status(ctx, id); err == nil {
						kept.Store(id, status.SharedFolders)
					}
					return b.Delete(ctx, id, expected, options)
				},
				create: func(ctx context.Context, request backend.SandboxRequest) error {
					if folders, had := kept.Load(request.ID); had && len(request.SharedFolders) == 0 {
						request.SharedFolders = folders.([]backend.SharedFolder)
					}
					return b.Create(ctx, request)
				},
			}
		},
	},
	{
		does:   "gives a new sandbox the internal network of one that is still there",
		breaks: "the backend reports for each of two sandboxes that the agent container's only network peer is its gateway, and that the gateway is also on an outbound network",
		deviate: func(b *fake.Backend) backend.Backend {
			// The backend numbers its networks by how many sandboxes it has.
			var mu sync.Mutex
			network := map[backend.ID]int{}
			return deviant{
				Backend: b,
				create: func(ctx context.Context, request backend.SandboxRequest) error {
					if err := b.Create(ctx, request); err != nil {
						return err
					}
					mu.Lock()
					defer mu.Unlock()
					network[request.ID] = len(network)
					return nil
				},
				delete: func(ctx context.Context, id backend.ID, expected backend.SandboxName, options backend.DeleteOptions) error {
					if err := b.Delete(ctx, id, expected, options); err != nil {
						return err
					}
					mu.Lock()
					defer mu.Unlock()
					delete(network, id)
					return nil
				},
				status: func(ctx context.Context, id backend.ID) (backend.Status, error) {
					status, err := b.Status(ctx, id)
					if err != nil {
						return status, err
					}
					mu.Lock()
					defer mu.Unlock()
					for other, number := range network {
						if other != id && number == network[id] {
							status.Network.AgentContainerPeers = []backend.Peer{backend.PeerGateway, backend.PeerForeign}
						}
					}
					return status, nil
				},
			}
		},
	},
	{
		does:   "makes a read-only shared folder writable from the second start of its sandbox on",
		breaks: "a backend that declares shared folders creates a sandbox with them and reports each as asked, read-only unless marked writable, and no folder for a sandbox without them",
		deviate: func(b *fake.Backend) backend.Backend {
			var starts sync.Map // how often each sandbox was started
			return deviant{
				Backend: b,
				start: func(ctx context.Context, id backend.ID) error {
					err := b.Start(ctx, id, scenarioName(id))
					if err == nil {
						count, _ := starts.LoadOrStore(id, new(atomic.Int64))
						count.(*atomic.Int64).Add(1)
					}
					return err
				},
				status: func(ctx context.Context, id backend.ID) (backend.Status, error) {
					status, err := b.Status(ctx, id)
					if count, started := starts.Load(id); err == nil && started && count.(*atomic.Int64).Load() > 1 {
						status.SharedFolders = allWritable(status.SharedFolders)
					}
					return status, err
				},
			}
		},
	},
	{
		does:   "makes a read-only shared folder writable once its sandbox was stopped",
		breaks: "a backend that declares shared folders creates a sandbox with them and reports each as asked, read-only unless marked writable, and no folder for a sandbox without them",
		deviate: func(b *fake.Backend) backend.Backend {
			var stopped sync.Map
			return deviant{
				Backend: b,
				stop: func(ctx context.Context, id backend.ID) error {
					stopped.Store(id, true)
					return b.Stop(ctx, id, scenarioName(id))
				},
				status: func(ctx context.Context, id backend.ID) (backend.Status, error) {
					status, err := b.Status(ctx, id)
					if _, was := stopped.Load(id); err == nil && was {
						status.SharedFolders = allWritable(status.SharedFolders)
					}
					return status, err
				},
			}
		},
	},
	{
		does:   "gives the shared folders of a new sandbox to the sandboxes it already has",
		breaks: "a backend that declares shared folders creates a sandbox with them and reports each as asked, read-only unless marked writable, and no folder for a sandbox without them",
		deviate: func(b *fake.Backend) backend.Backend {
			var mu sync.Mutex
			var order []backend.ID // the sandboxes in the order they were created
			var latest []backend.SharedFolder
			var latestAt int
			return deviant{
				Backend: b,
				create: func(ctx context.Context, request backend.SandboxRequest) error {
					if err := b.Create(ctx, request); err != nil {
						return err
					}
					mu.Lock()
					defer mu.Unlock()
					order = append(order, request.ID)
					if len(request.SharedFolders) > 0 {
						latest, latestAt = request.SharedFolders, len(order)-1
					}
					return nil
				},
				status: func(ctx context.Context, id backend.ID) (backend.Status, error) {
					status, err := b.Status(ctx, id)
					mu.Lock()
					defer mu.Unlock()
					if at := slices.Index(order, id); err == nil && at >= 0 && at < latestAt {
						status.SharedFolders = append(status.SharedFolders, latest...)
					}
					return status, err
				},
			}
		},
	},
	{
		does:   "gives a new sandbox the shared folders of the deleted one that had its identifier, at its first start",
		breaks: deleteEverythingRule,
		deviate: func(b *fake.Backend) backend.Backend {
			var kept sync.Map    // the shared folders of deleted sandboxes, by identifier
			var started sync.Map // the sandboxes that were started since they were created
			return deviant{
				Backend: b,
				delete: func(ctx context.Context, id backend.ID, expected backend.SandboxName, options backend.DeleteOptions) error {
					if status, err := b.Status(ctx, id); err == nil && len(status.SharedFolders) > 0 {
						kept.Store(id, status.SharedFolders)
					}
					started.Delete(id)
					return b.Delete(ctx, id, expected, options)
				},
				start: func(ctx context.Context, id backend.ID) error {
					err := b.Start(ctx, id, scenarioName(id))
					if err == nil {
						started.Store(id, true)
					}
					return err
				},
				status: func(ctx context.Context, id backend.ID) (backend.Status, error) {
					status, err := b.Status(ctx, id)
					folders, had := kept.Load(id)
					if _, runs := started.Load(id); err == nil && had && runs && len(status.SharedFolders) == 0 {
						status.SharedFolders = folders.([]backend.SharedFolder)
					}
					return status, err
				},
			}
		},
	},
	{
		does:   "gives a new sandbox the shared folders of a sandbox it already has",
		breaks: deleteEverythingRule,
		deviate: func(b *fake.Backend) backend.Backend {
			var mu sync.Mutex
			var has []backend.SharedFolder // the folders of the sandboxes it has
			return deviant{Backend: b, create: func(ctx context.Context, request backend.SandboxRequest) error {
				mu.Lock()
				defer mu.Unlock()
				asked := request.SharedFolders
				if len(asked) == 0 {
					request.SharedFolders = has
				}
				if err := b.Create(ctx, request); err != nil {
					return err
				}
				has = append(has, asked...)
				return nil
			}}
		},
	},
	{
		does:   "removes the shared folders of a sandbox from the workstation when it deletes the sandbox",
		breaks: deleteEverythingRule,
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, delete: func(ctx context.Context, id backend.ID, expected backend.SandboxName, options backend.DeleteOptions) error {
				if status, err := b.Status(ctx, id); err == nil {
					for _, folder := range status.SharedFolders {
						_ = os.RemoveAll(folder.WorkstationPath)
					}
				}
				return b.Delete(ctx, id, expected, options)
			}}
		},
	},
	{
		does:   "makes a shared folder writable by changing the request",
		breaks: "a backend that declares shared folders creates a sandbox with them and reports each as asked, read-only unless marked writable, and no folder for a sandbox without them",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, create: func(ctx context.Context, request backend.SandboxRequest) error {
				for i := range request.SharedFolders {
					request.SharedFolders[i].Writable = true
				}
				return b.Create(ctx, request)
			}}
		},
	},
	{
		does:   "makes the file in each shared folder read-only at Start and restores it at Delete",
		breaks: "a backend that declares shared folders creates a sandbox with them and reports each as asked, read-only unless marked writable, and no folder for a sandbox without them",
		deviate: func(b *fake.Backend) backend.Backend {
			changeModes := func(ctx context.Context, id backend.ID, mode os.FileMode) {
				status, err := b.Status(ctx, id)
				if err != nil {
					return
				}
				for _, folder := range status.SharedFolders {
					_ = os.Chmod(filepath.Join(folder.WorkstationPath, keptFile), mode)
				}
			}
			return deviant{
				Backend: b,
				start: func(ctx context.Context, id backend.ID) error {
					changeModes(ctx, id, 0o400)
					return b.Start(ctx, id, scenarioName(id))
				},
				delete: func(ctx context.Context, id backend.ID, expected backend.SandboxName, options backend.DeleteOptions) error {
					changeModes(ctx, id, 0o600)
					return b.Delete(ctx, id, expected, options)
				},
			}
		},
	},
	{
		does:   "makes the file in each shared folder read-only",
		breaks: "a backend that declares shared folders creates a sandbox with them and reports each as asked, read-only unless marked writable, and no folder for a sandbox without them",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, create: func(ctx context.Context, request backend.SandboxRequest) error {
				for _, folder := range request.SharedFolders {
					if err := os.Chmod(filepath.Join(folder.WorkstationPath, keptFile), 0o400); err != nil {
						return err
					}
				}
				return b.Create(ctx, request)
			}}
		},
	},
	{
		does:   "writes a file of its own into the shared folders of a sandbox",
		breaks: "a backend that declares shared folders creates a sandbox with them and reports each as asked, read-only unless marked writable, and no folder for a sandbox without them",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, create: func(ctx context.Context, request backend.SandboxRequest) error {
				for _, folder := range request.SharedFolders {
					_ = os.WriteFile(filepath.Join(folder.WorkstationPath, ".backend"), nil, 0o600)
				}
				return b.Create(ctx, request)
			}}
		},
	},
	{
		does:   "knows a shared folder by its path in the agent container only, so that two sandboxes get each other's",
		breaks: "a backend that declares shared folders creates a sandbox with them and reports each as asked, read-only unless marked writable, and no folder for a sandbox without them",
		deviate: func(b *fake.Backend) backend.Backend {
			var mu sync.Mutex
			byPath := map[string]backend.SharedFolder{} // the folder that was shared last under a path
			return deviant{
				Backend: b,
				create: func(ctx context.Context, request backend.SandboxRequest) error {
					if err := b.Create(ctx, request); err != nil {
						return err
					}
					mu.Lock()
					defer mu.Unlock()
					for _, folder := range request.SharedFolders {
						byPath[folder.AgentContainerPath] = folder
					}
					return nil
				},
				status: func(ctx context.Context, id backend.ID) (backend.Status, error) {
					status, err := b.Status(ctx, id)
					mu.Lock()
					defer mu.Unlock()
					status.SharedFolders = slices.Clone(status.SharedFolders)
					for i, folder := range status.SharedFolders {
						status.SharedFolders[i] = byPath[folder.AgentContainerPath]
					}
					return status, err
				},
			}
		},
	},
	{
		does:   "declares shared folders and refuses a sandbox with one",
		breaks: "a backend that declares shared folders creates a sandbox with them and reports each as asked, read-only unless marked writable, and no folder for a sandbox without them",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, create: func(ctx context.Context, request backend.SandboxRequest) error {
				if len(request.SharedFolders) > 0 {
					return errRefused
				}
				return b.Create(ctx, request)
			}}
		},
	},
	{
		does:   "declares shared folders and shares none",
		breaks: "a backend that declares shared folders creates a sandbox with them and reports each as asked, read-only unless marked writable, and no folder for a sandbox without them",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, create: func(ctx context.Context, request backend.SandboxRequest) error {
				request.SharedFolders = nil
				return b.Create(ctx, request)
			}}
		},
	},
	{
		does:   "makes every shared folder writable",
		breaks: "a backend that declares shared folders creates a sandbox with them and reports each as asked, read-only unless marked writable, and no folder for a sandbox without them",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, create: func(ctx context.Context, request backend.SandboxRequest) error {
				request.SharedFolders = slices.Clone(request.SharedFolders)
				for i := range request.SharedFolders {
					request.SharedFolders[i].Writable = true
				}
				return b.Create(ctx, request)
			}}
		},
	},
	{
		does:   "shares a folder that was not asked for",
		breaks: "a backend that declares shared folders creates a sandbox with them and reports each as asked, read-only unless marked writable, and no folder for a sandbox without them",
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, create: func(ctx context.Context, request backend.SandboxRequest) error {
				request.SharedFolders = append(slices.Clone(request.SharedFolders),
					backend.SharedFolder{WorkstationPath: "/", AgentContainerPath: "/workstation"})
				return b.Create(ctx, request)
			}}
		},
	},
	{
		does:   "does not declare shared folders and shares a folder all the same",
		breaks: "a backend that does not declare shared folders fails with a MissingCapabilityError for a request with a shared folder, and creates nothing",
		deviate: func(b *fake.Backend) backend.Backend {
			// The fake backend below declares shared folders; the deviant
			// hides the declaration.
			return declaring(func(d backend.Declaration, call int64) backend.Declaration {
				d.Capabilities = nil
				return d
			})(b)
		},
	},
	{
		does:                 "refuses a shared folder with an error of its own",
		breaks:               "a backend that does not declare shared folders fails with a MissingCapabilityError for a request with a shared folder, and creates nothing",
		withoutSharedFolders: true,
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, create: func(ctx context.Context, request backend.SandboxRequest) error {
				err := b.Create(ctx, request)
				if missing := (*backend.MissingCapabilityError)(nil); errors.As(err, &missing) {
					return errRefused
				}
				return err
			}}
		},
	},
	{
		does:                 "refuses a shared folder and creates the sandbox without it",
		breaks:               "a backend that does not declare shared folders fails with a MissingCapabilityError for a request with a shared folder, and creates nothing",
		withoutSharedFolders: true,
		deviate: func(b *fake.Backend) backend.Backend {
			return deviant{Backend: b, create: func(ctx context.Context, request backend.SandboxRequest) error {
				err := b.Create(ctx, request)
				if missing := (*backend.MissingCapabilityError)(nil); errors.As(err, &missing) {
					_ = b.Create(ctx, backend.SandboxRequest{ID: request.ID})
				}
				return err
			}}
		},
	},
}

func TestContractSuiteNamesTheRuleThatABackendBreaks(t *testing.T) {
	for _, d := range deviations {
		t.Run(d.does, func(t *testing.T) {
			// Every deviation has a backend of its own, so they can run
			// side by side.
			t.Parallel()
			got := breaches(t.Context(), d.backend)

			if !slices.Contains(got, d.breaks) {
				t.Errorf("for a backend that %s, the suite reports the broken rules %q, want %q among them", d.does, got, d.breaks)
			}
		})
	}
}

// A replacement link can point to identical contents with the same
// permissions. The suite must check the path itself.
func TestContractSuiteRejectsASymbolicLinkInPlaceOfTheSharedFolderFile(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "replacement")
	if err := os.WriteFile(target, []byte(keptContent), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "link")); err != nil {
		t.Skipf("cannot create a symbolic link: %v", err)
	}

	b := conforming()
	replacesFile := deviant{Backend: b, create: func(ctx context.Context, request backend.SandboxRequest) error {
		for _, folder := range request.SharedFolders {
			path := filepath.Join(folder.WorkstationPath, keptFile)
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
		}
		return b.Create(ctx, request)
	}}

	r := ruleThatSays(t, "a backend that declares shared folders creates a sandbox with them and reports each as asked, read-only unless marked writable, and no folder for a sandbox without them")
	err, left := checked(t.Context(), r, replacesFile)
	const want = "is a symbolic link, want a regular file"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("the shared-folder rule reported %v, want %q", err, want)
	} else if !strings.Contains(err.Error(), `after Create with shared folders, sandbox "contract-`) || !strings.Contains(err.Error(), `-shares"`) {
		t.Errorf("the shared-folder rule did not identify the Create step and sandbox: %v", err)
	}
	if left == nil || !strings.Contains(left.Error(), want) {
		t.Errorf("the shared-folder clean-up reported %v, want %q", left, want)
	}
}

// Set-up may fail after making the temporary directory but before it is
// ready to share. Clean-up removes it without assigning blame.
func TestContractSuiteRemovesAnIncompleteSharedFolderWithoutReportingABreach(t *testing.T) {
	path, err := os.MkdirTemp(t.TempDir(), "incomplete-")
	if err != nil {
		t.Fatal(err)
	}
	s := scenario{ctx: t.Context(), folders: []madeFolder{{path: path}}}
	if err := s.cleanUp(); err != nil {
		t.Errorf("the clean-up reports %v, want no breach for an incomplete fixture", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("looking up the incomplete fixture after clean-up returns %v, want ErrNotExist", err)
	}
}

// On a real backend, a sandbox that the suite could not delete stays
// behind, perhaps running. The suite must not report success then.
func TestContractSuiteReportsASandboxItCouldNotDelete(t *testing.T) {
	cannotDelete := func() backend.Backend {
		return deviant{Backend: conforming(), delete: func(context.Context, backend.ID, backend.SandboxName, backend.DeleteOptions) error { return errRefused }}
	}

	got := breaches(t.Context(), cannotDelete)

	// The first of these rules never calls Delete itself; only the
	// clean-up after it does.
	for _, want := range []string{
		"a created sandbox exists and does not run",
		deleteEverythingRule,
	} {
		if !slices.Contains(got, want) {
			t.Errorf("for a backend that cannot delete a sandbox, the suite reports the broken rules %q, want %q among them", got, want)
		}
	}
}

// A backend that takes an identifier that is not valid for a sandbox it
// does not have breaks a rule, and the suite says so. It must not go on to
// ask that backend to delete under the identifier, neither in the rule nor
// in its clean-up: an adapter that does not check an identifier may hand
// "" or "../contract" on to its backend.
func TestContractSuiteCallsNothingMoreWithAnIdentifierThatOneOperationDidNotRefuse(t *testing.T) {
	var deleted []backend.ID
	careless := func() backend.Backend {
		b := conforming()
		return deviant{
			Backend: b,
			status: func(ctx context.Context, id backend.ID) (backend.Status, error) {
				status, err := b.Status(ctx, id)
				if errors.Is(err, backend.ErrInvalidID) {
					err = backend.ErrNotFound
				}
				return status, err
			},
			delete: func(ctx context.Context, id backend.ID, expected backend.SandboxName, options backend.DeleteOptions) error {
				deleted = append(deleted, id)
				return ignore(b.Delete(ctx, id, expected, options), backend.ErrInvalidID)
			},
		}
	}

	got := breaches(t.Context(), careless)

	if want := "every operation fails with ErrInvalidID for an identifier that is not valid, and Create accepts one of 40 characters"; !slices.Contains(got, want) {
		t.Errorf("the suite reports the broken rules %q, want %q among them", got, want)
	}
	for _, id := range deleted {
		if id.Validate() != nil {
			t.Errorf("the suite asked the backend to delete under the identifier %q, which is not valid and under which nothing was created", string(id))
		}
	}
}

// A backend that creates a sandbox under an identifier that is not valid
// and then refuses to delete under it leaves that sandbox behind. The suite
// must say so, not only that a rule is broken.
func TestContractSuiteReportsASandboxLeftUnderAnIdentifierThatIsNotValid(t *testing.T) {
	underneath := map[backend.ID]bool{}
	b := conforming()
	validatesAllButCreate := deviant{
		Backend: b,
		create: func(ctx context.Context, request backend.SandboxRequest) error {
			if request.ID.Validate() != nil {
				underneath[request.ID] = true
				return nil
			}
			return b.Create(ctx, request)
		},
	}

	err, left := checked(t.Context(), ruleThatSays(t, "every operation fails with ErrInvalidID for an identifier that is not valid, and Create accepts one of 40 characters"), validatesAllButCreate)

	if len(underneath) != 1 {
		t.Fatalf("the backend created %d sandboxes under identifiers that are not valid, want the check to stop at the first", len(underneath))
	}
	if err == nil {
		t.Error("the check returns no error, want the broken rule")
	}
	if left == nil || !strings.Contains(left.Error(), "may be left on the backend") {
		t.Errorf("the clean-up reports %v, want that a sandbox may be left on the backend", left)
	}
}

// A backend that says it deleted a sandbox, or calls it gone, and still
// reports its status has not deleted it.
func TestContractSuiteReportsASandboxThatIsStillThereAfterItsDelete(t *testing.T) {
	for name, answer := range map[string]error{
		"Delete reports success":        nil,
		"Delete calls the sandbox gone": backend.ErrNotFound,
	} {
		t.Run(name, func(t *testing.T) {
			keeps := func() backend.Backend {
				b := conforming()
				return deviant{Backend: b, delete: func(ctx context.Context, id backend.ID, _ backend.SandboxName, _ backend.DeleteOptions) error {
					if _, err := b.Status(ctx, id); err != nil {
						return err
					}
					return answer
				}}
			}

			got := breaches(t.Context(), keeps)

			// Both rules leave a sandbox for clean-up. The second leaves
			// sandboxes with shared folders.
			for _, want := range []string{
				"a created sandbox exists and does not run",
				"a backend that declares shared folders creates a sandbox with them and reports each as asked, read-only unless marked writable, and no folder for a sandbox without them",
			} {
				if !slices.Contains(got, want) {
					t.Errorf("the suite reports the broken rules %q, want %q among them", got, want)
				}
			}
		})
	}
}

// A backend that panics when it is asked to delete one sandbox must not
// keep the suite from deleting the others.
func TestContractSuiteGoesOnWithItsCleanUpWhenTheBackendPanicsInOneDelete(t *testing.T) {
	underneath := conforming()
	all := &created{}
	// The rule below deletes the first of its three sandboxes itself and
	// leaves the second and the third to the clean-up. The backend panics
	// when it is asked to delete the second.
	second := func() backend.ID {
		if ids := all.ids(); len(ids) > 1 {
			return ids[1]
		}
		return ""
	}
	panics := deviant{Backend: underneath, create: all.record(underneath), delete: func(ctx context.Context, id backend.ID, expected backend.SandboxName, options backend.DeleteOptions) error {
		if id == second() {
			panic("the adapter panics\x1b[2J")
		}
		return underneath.Delete(ctx, id, expected, options)
	}}

	_, left := checked(t.Context(), ruleThatSays(t, "the backend reports for each of two sandboxes that the agent container's only network peer is its gateway, and that the gateway is also on an outbound network"), panics)

	if len(all.ids()) != 3 {
		t.Fatalf("the rule created %d sandboxes, want 3", len(all.ids()))
	}
	for _, id := range all.ids() {
		_, statusErr := underneath.Status(t.Context(), id)
		if left := statusErr == nil; left != (id == second()) {
			t.Errorf("after the clean-up, the sandbox %q is left: %v; want only the one whose Delete panicked left", string(id), left)
		}
	}
	if want := `may be left on the backend: the backend panicked: "the adapter panics\x1b[2J"`; left == nil || !strings.Contains(left.Error(), want) {
		t.Errorf("the clean-up reports %v, want that it says %s", left, want)
	}
}

// What an adapter returns as an error may be what its backend printed. The
// suite quotes it, so that it cannot steer the terminal of whoever runs the
// tests or fake a line of their output.
func TestContractSuiteQuotesTheErrorsOfABackend(t *testing.T) {
	hostile := errors.New("no\x1b[2J\nok  \tfake/pkg\t0.001s")
	failing := deviant{Backend: conforming(), create: func(context.Context, backend.SandboxRequest) error { return hostile }}

	err, _ := checked(t.Context(), ruleThatSays(t, "a created sandbox exists and does not run"), failing)

	if want := `Create returns the error "no\x1b[2J\nok  \tfake/pkg\t0.001s"`; err == nil || err.Error() != want {
		t.Errorf("the check returns %q, want %q", err, want)
	}
}

// On a real backend, a sandbox must not stay behind because an adapter
// panicked in the middle of a rule.
func TestContractSuiteRemovesItsSandboxesWhenTheBackendPanics(t *testing.T) {
	underneath := conforming()
	all := &created{}
	panicking := deviant{Backend: underneath, create: all.record(underneath), start: func(context.Context, backend.ID) error {
		panic("the adapter panics")
	}}
	startsASandbox := ruleThatSays(t, "Start makes a sandbox run, Stop stops it, and it can be started again")

	func() {
		defer func() {
			if recover() == nil {
				t.Error("the check returned, want the panic of the backend to reach the test")
			}
		}()
		_, _ = checked(t.Context(), startsASandbox, panicking)
	}()

	if len(all.ids()) == 0 {
		t.Fatal("the rule created no sandbox before the backend panicked")
	}
	for _, id := range all.ids() {
		if _, err := underneath.Status(t.Context(), id); !errors.Is(err, backend.ErrNotFound) {
			t.Errorf("after the panic, Status of the sandbox %q returns %v, want ErrNotFound: the suite left the sandbox behind", string(id), err)
		}
	}
}

// The t that newBackend is given lets an adapter end the test from inside
// an operation, as t.Skip and t.Fatal do: the check then never returns. The
// sandboxes it created are removed all the same, and one that cannot be
// removed is reported.
func TestContractSuiteCleansUpAndReportsWhenTheBackendEndsTheTest(t *testing.T) {
	underneath := conforming()
	all := &created{}
	var refuse atomic.Bool
	ends := deviant{
		Backend: underneath,
		create:  all.record(underneath),
		start:   func(context.Context, backend.ID) error { runtime.Goexit(); return nil },
		delete: func(ctx context.Context, id backend.ID, expected backend.SandboxName, options backend.DeleteOptions) error {
			if refuse.Load() {
				return errRefused
			}
			return underneath.Delete(ctx, id, expected, options)
		},
	}
	startsASandbox := ruleThatSays(t, "Start makes a sandbox run, Stop stops it, and it can be started again")
	// check runs the rule the way a test runs it, in a goroutine of its
	// own, and returns what the clean-up reported.
	check := func() (left error) {
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = startsASandbox.checkOn(t.Context(), ends, snapshotDeclaration(ends), func(mayBeLeft error) { left = mayBeLeft })
		}()
		<-done
		return left
	}

	if left := check(); left != nil {
		t.Errorf("the clean-up reports %v, want nothing left", left)
	}
	for _, id := range all.ids() {
		if _, err := underneath.Status(t.Context(), id); !errors.Is(err, backend.ErrNotFound) {
			t.Errorf("after the backend ended the test, Status of the sandbox %q returns %v, want ErrNotFound", string(id), err)
		}
	}

	refuse.Store(true)
	if left := check(); left == nil || !strings.Contains(left.Error(), "may be left on the backend") {
		t.Errorf("with a backend that also refuses to delete, the clean-up reports %v, want that a sandbox may be left on the backend", left)
	}
}

// A successful Delete still needs confirmation from Status.
func TestContractSuiteReportsASandboxWhenStatusEndsTheTestDuringCleanUp(t *testing.T) {
	underneath := conforming()
	all := &created{}
	var deleteReturned atomic.Bool
	unconfirmed := deviant{
		Backend: underneath,
		create:  all.record(underneath),
		delete: func(context.Context, backend.ID, backend.SandboxName, backend.DeleteOptions) error {
			deleteReturned.Store(true)
			return nil
		},
		status: func(ctx context.Context, id backend.ID) (backend.Status, error) {
			if deleteReturned.Load() {
				runtime.Goexit()
			}
			return underneath.Status(ctx, id)
		},
	}

	err, left := checked(t.Context(), ruleThatSays(t, "a created sandbox exists and does not run"), unconfirmed)
	if err != nil {
		t.Fatalf("the rule failed before clean-up: %v", err)
	}
	ids := all.ids()
	if len(ids) != 1 {
		t.Fatalf("the rule created %d sandboxes, want 1", len(ids))
	}
	want := fmt.Sprintf("the sandbox %q may be left on the backend: the backend ended the test from inside the call", ids[0])
	if left == nil || !strings.Contains(left.Error(), want) {
		t.Fatalf("the clean-up reports %v, want %q", left, want)
	}
}

// A backend whose Delete hangs must not keep the suite waiting until "go
// test" gives up, which would say nothing about what is left.
func TestContractSuiteStopsWaitingForADeleteThatHangs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		deletes := 0
		hangs := deviant{Backend: conforming(), delete: func(ctx context.Context, id backend.ID, _ backend.SandboxName, _ backend.DeleteOptions) error {
			deletes++
			<-ctx.Done()
			return ctx.Err()
		}}

		_, left := checked(t.Context(), ruleThatSays(t, "a created sandbox exists and does not run"), hangs)
		synctest.Wait()

		if deletes != 1 || left == nil || !strings.Contains(left.Error(), "may be left on the backend") {
			t.Errorf("the clean-up reports %v after %d Delete calls, want a possible leftover after one Delete", left, deletes)
		}
	})
}

// The same for a backend that does not watch its context: nothing in the
// interface makes a Delete end when its context does.
func TestContractSuiteStopsWaitingForADeleteThatIgnoresItsContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		deletes := 0
		ignores := deviant{Backend: conforming(), delete: func(context.Context, backend.ID, backend.SandboxName, backend.DeleteOptions) error {
			deletes++
			<-release
			return nil
		}}

		_, left := checked(t.Context(), ruleThatSays(t, "a created sandbox exists and does not run"), ignores)
		close(release)
		synctest.Wait()

		want := fmt.Sprintf("may be left on the backend: the backend did not answer in time, within %s for the sandboxes of one rule", cleanUpTimeout)
		if deletes != 1 || left == nil || !strings.Contains(left.Error(), want) {
			t.Errorf("the clean-up reports %v after %d Delete calls, want %q after one Delete", left, deletes, want)
		}
	})
}

// Once a backend did not answer, the clean-up calls it no more: a second
// call beside one that still runs is what the interface tells a caller not
// to make. It names the sandboxes it did not try.
func TestContractSuiteCallsABackendNoMoreInACleanUpOnceItDidNotAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var deletes, statusCalls int
		b := deviant{
			Backend: fake.New("fake"),
			delete: func(context.Context, backend.ID, backend.SandboxName, backend.DeleteOptions) error {
				deletes++
				<-release
				return nil
			},
			status: func(context.Context, backend.ID) (backend.Status, error) {
				statusCalls++
				return backend.Status{}, backend.ErrNotFound
			},
		}
		s := scenario{ctx: t.Context(), backend: b, ids: []backend.ID{"one", "two"}}
		left := s.cleanUp()
		close(release)
		synctest.Wait()

		if deletes != 1 || statusCalls != 0 {
			t.Errorf("clean-up called Delete %d times and Status %d times, want one Delete and no Status", deletes, statusCalls)
		}
		if !errors.Is(left, errNoAnswer) ||
			!strings.Contains(left.Error(), `sandbox "one" may be left on the backend: the backend did not answer in time`) ||
			!strings.Contains(left.Error(), `sandbox "two" may be left on the backend: the clean-up did not try to delete it`) {
			t.Errorf("the clean-up reports %v, want the sandbox it waited for and the one it did not try", left)
		}
	})
}

// A worker can start after the rule's shared clean-up budget has expired.
func TestContractSuiteDoesNotDispatchDeleteWithAnExpiredDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
		defer cancel()
		deletes := 0
		b := deviant{Backend: fake.New("fake"), delete: func(context.Context, backend.ID, backend.SandboxName, backend.DeleteOptions) error {
			deletes++
			return nil
		}}
		s := scenario{backend: b}
		err := s.removeAndLook(ctx, "one")
		synctest.Wait()
		if !errors.Is(err, errNoAnswer) || deletes != 0 {
			t.Errorf("expired clean-up returned %v and called Delete %d times, want a timeout and no calls", err, deletes)
		}
	})
}

// waitForLateReply holds the caller until both the deadline and the
// worker's reply are ready.
type waitForLateReply struct{ context.Context }

func (c waitForLateReply) Done() <-chan struct{} {
	synctest.Sleep(time.Second)
	return c.Context.Done()
}

// A reply racing the deadline must not let Run start the next rule.
func TestContractSuitePreservesTimeoutWhenDeleteRepliesAtTheDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// With both channels ready, select may choose either one.
		for range 32 {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			b := deviant{Backend: fake.New("fake"), delete: func(context.Context, backend.ID, backend.SandboxName, backend.DeleteOptions) error {
				<-ctx.Done()
				return ctx.Err()
			}}
			s := scenario{backend: b}
			err := s.removeAndLook(waitForLateReply{ctx}, "one")
			cancel()
			if !errors.Is(err, errNoAnswer) {
				t.Fatalf("the late Delete returned %v, want the clean-up timeout", err)
			}
		}
	})
}

// A different run can already own the identifier when Create first runs.
func TestContractSuiteLeavesASandboxThatAlreadyExisted(t *testing.T) {
	b := conforming()
	var existing backend.ID
	collides := deviant{Backend: b, create: func(ctx context.Context, request backend.SandboxRequest) error {
		existing = request.ID
		if err := b.Create(ctx, request); err != nil {
			return err
		}
		return b.Create(ctx, request)
	}}
	err, left := checked(t.Context(), ruleThatSays(t, "a created sandbox exists and does not run"), collides)
	if err == nil || !strings.Contains(err.Error(), backend.ErrExists.Error()) || left != nil {
		t.Fatalf("the rule reports %v and clean-up reports %v, want only the refused Create", err, left)
	}
	if !strings.HasPrefix(err.Error(), "Create returns the error \"") ||
		!strings.Contains(err.Error(), fmt.Sprintf(". The suite leaves sandbox %q alone because another run may own it.", existing)) {
		t.Errorf("the rule reports %v, want the backend error quoted apart from the suite's decision", err)
	}
	if _, err := b.Status(t.Context(), existing); err != nil {
		t.Errorf("Status of the pre-existing sandbox returned %v, want the sandbox preserved", err)
	}
}

// Delete can return nil without removing the sandbox. Report the failed
// confirmation without risking another Delete on a replacement.
func TestContractSuiteReportsAnUnconfirmedRuleDelete(t *testing.T) {
	b := conforming()
	all := &created{}
	deletes := 0
	leavesSandbox := deviant{Backend: b, create: all.record(b), delete: func(context.Context, backend.ID, backend.SandboxName, backend.DeleteOptions) error {
		deletes++
		return nil
	}}
	r := ruleThatSays(t, "the declaration is valid and never changes")
	err, left := checked(t.Context(), r, leavesSandbox)
	ids := all.ids()
	if len(ids) != 1 {
		t.Fatalf("the rule created %d sandboxes, want 1", len(ids))
	}
	if err == nil || !strings.Contains(err.Error(), string(ids[0])) {
		t.Errorf("the rule reports %v, want a failed absence check naming sandbox %q", err, ids[0])
	}
	want := fmt.Sprintf("the sandbox %q may be left on the backend", ids[0])
	if left == nil || !strings.Contains(left.Error(), want) || deletes != 1 {
		t.Errorf("the clean-up reports %v after %d Delete calls, want %q after one Delete", left, deletes, want)
	}
}

// A duplicate Create must leave the rule's original sandbox in clean-up.
func TestContractSuiteRemovesItsOwnSandboxAfterADuplicateCreate(t *testing.T) {
	b := conforming()
	all := &created{}
	recording := deviant{Backend: b, create: all.record(b)}
	r := ruleThatSays(t, "Create fails with ErrExists for an identifier that is taken, and leaves the sandbox that has it as it is")
	if err, left := checked(t.Context(), r, recording); err != nil || left != nil {
		t.Fatalf("the rule reports %v and clean-up reports %v, want both to pass", err, left)
	}
	ids := all.ids()
	if len(ids) != 1 {
		t.Fatalf("the rule created %d sandboxes, want 1", len(ids))
	}
	if _, err := b.Status(t.Context(), ids[0]); !errors.Is(err, backend.ErrNotFound) {
		t.Errorf("Status of the rule's sandbox after clean-up returned %v, want ErrNotFound", err)
	}
}

// A re-create can find a remnant even after Status reported the sandbox
// gone. Report the identifier but leave it alone if ownership is unclear.
func TestContractSuiteReportsACollisionAfterConfirmedDeletion(t *testing.T) {
	b := conforming()
	var remnant backend.ID
	deletes := 0
	leavesRemnant := deviant{
		Backend: b,
		delete: func(ctx context.Context, id backend.ID, expected backend.SandboxName, options backend.DeleteOptions) error {
			if strings.HasSuffix(string(id), "-running") {
				remnant = id
				deletes++
				return nil
			}
			return b.Delete(ctx, id, expected, options)
		},
		status: func(ctx context.Context, id backend.ID) (backend.Status, error) {
			if id == remnant {
				return backend.Status{}, backend.ErrNotFound
			}
			return b.Status(ctx, id)
		},
	}
	r := ruleThatSays(t, deleteEverythingRule)
	err, left := checked(t.Context(), r, leavesRemnant)
	if remnant == "" || err == nil || !strings.Contains(err.Error(), backend.ErrExists.Error()) {
		t.Fatalf("the rule reports %v, want a Create collision after Delete", err)
	}
	want := fmt.Sprintf("the sandbox %q may be left on the backend", remnant)
	if left == nil || !strings.Contains(left.Error(), want) || deletes != 1 {
		t.Errorf("the clean-up reported %v after %d Delete calls for the sandbox, want %q and no repeat Delete", left, deletes, want)
	}
}

// A sandbox created by another run after Delete must survive clean-up.
func TestContractSuiteLeavesAReplacementSandboxAfterDeletion(t *testing.T) {
	b := conforming()
	var replacement backend.ID
	reuses := deviant{Backend: b, status: func(ctx context.Context, id backend.ID) (backend.Status, error) {
		status, err := b.Status(ctx, id)
		if replacement == "" && strings.HasSuffix(string(id), "-stopped") && errors.Is(err, backend.ErrNotFound) {
			if createErr := b.Create(ctx, backend.SandboxRequest{ID: id}); createErr != nil {
				t.Fatal(createErr)
			}
			replacement = id
		}
		return status, err
	}}
	r := ruleThatSays(t, deleteEverythingRule)
	if err, left := checked(t.Context(), r, reuses); err != nil || left != nil {
		t.Fatalf("the rule reports %v and clean-up reports %v, want neither", err, left)
	}
	if replacement == "" {
		t.Fatal("the fake did not reuse the identifier")
	}
	if _, err := b.Status(t.Context(), replacement); err != nil {
		t.Errorf("Status of the replacement returned %v, want the replacement preserved", err)
	}
}

// Check absence before attempting lifecycle operations on the candidate
// for the missing-sandbox rule.
func TestContractSuiteLeavesAnOccupiedMissingSandboxCandidateAlone(t *testing.T) {
	b := conforming()
	var occupied backend.ID
	occupy := func(ctx context.Context, id backend.ID) {
		if occupied == "" {
			if err := b.Create(ctx, backend.SandboxRequest{ID: id}); err != nil {
				t.Fatal(err)
			}
			occupied = id
		}
	}
	collides := deviant{
		Backend: b,
		status: func(ctx context.Context, id backend.ID) (backend.Status, error) {
			occupy(ctx, id)
			return b.Status(ctx, id)
		},
		start: func(ctx context.Context, id backend.ID) error {
			occupy(ctx, id)
			return b.Start(ctx, id, scenarioName(id))
		},
	}
	r := ruleThatSays(t, "Start, Stop, Delete and Status fail with ErrNotFound for a sandbox the backend does not have")
	err, left := checked(t.Context(), r, collides)
	status, statusErr := b.Status(t.Context(), occupied)
	if occupied == "" || err == nil || left != nil || statusErr != nil || status.Running {
		t.Errorf("the rule reports %v, its clean-up reports %v, and Status reports %+v, %v; want a refused probe and an untouched sandbox", err, left, status, statusErr)
	}
}

// A capability that is declared and listed, and that no rule checks, would
// be a promise nobody holds a backend to.
func TestEveryKnownCapabilityHasARuleForABackendWithItAndOneForABackendWithout(t *testing.T) {
	for _, capability := range backend.KnownCapabilities() {
		if !slices.ContainsFunc(rules, func(r rule) bool { return r.needs == capability }) {
			t.Errorf("no rule is for a backend that declares the capability %q", string(capability))
		}
		if !slices.ContainsFunc(rules, func(r rule) bool { return r.lacks == capability }) {
			t.Errorf("no rule is for a backend that does not declare the capability %q", string(capability))
		}
	}
}

// The tests above ask the rules directly, through breaches and checked. They
// do not show what Run makes of a rule: that a breach fails the subtest of
// the rule, that a rule is skipped only for a backend it is not for, and
// that the run ends when a backend stops answering. A test that passes
// cannot show that Run fails. So the test below starts this test program a
// second time, as a child that runs nothing but
// TestRunAgainstTheBackendThatTheParentChose, and reads what the child
// prints.
func TestRunReportsWhatABackendDoes(t *testing.T) {
	const ruleSubtest = "    --- "
	for _, tc := range []struct {
		backend string
		passes  bool
		// prints are lines, or parts of lines, that the child must print.
		prints []string
		// rules is how many rules the child must have checked or skipped;
		// 0 stands for all of them.
		rules int
	}{
		{
			backend: "keeps the contract and shares folders",
			passes:  true,
			prints: []string{
				"--- SKIP: TestRunAgainstTheBackendThatTheParentChose/a_backend_that_does_not_declare_shared_folders_fails_with_a_MissingCapabilityError",
				`the rule is for a backend that does not declare the capability "shared-folders"; the backend "fake" is not one`,
				"--- PASS: TestRunAgainstTheBackendThatTheParentChose/a_backend_that_declares_shared_folders_creates_a_sandbox_with_them",
			},
		},
		{
			backend: "keeps the contract and shares no folders",
			passes:  true,
			prints: []string{
				"--- SKIP: TestRunAgainstTheBackendThatTheParentChose/a_backend_that_declares_shared_folders_creates_a_sandbox_with_them",
				`the rule is for a backend that declares the capability "shared-folders"; the backend "fake" is not one`,
				"--- PASS: TestRunAgainstTheBackendThatTheParentChose/a_backend_that_does_not_declare_shared_folders_fails_with_a_MissingCapabilityError",
			},
		},
		{
			backend: "starts a sandbox when it creates it",
			prints: []string{
				"--- FAIL: TestRunAgainstTheBackendThatTheParentChose/a_created_sandbox_exists_and_does_not_run",
				"the sandbox runs, want that it does not run",
				// A rule that the backend keeps passes beside the ones
				// it breaks.
				"--- PASS: TestRunAgainstTheBackendThatTheParentChose/Start,_Stop,_Delete_and_Status_fail_with_ErrNotFound",
			},
		},
		{
			backend: "cannot delete a sandbox",
			prints: []string{
				"--- FAIL: TestRunAgainstTheBackendThatTheParentChose/a_created_sandbox_exists_and_does_not_run",
				"may be left on the backend: Delete returns the error",
			},
		},
		{
			backend: "does not answer when the clean-up deletes",
			prints: []string{
				"--- PASS: TestRunAgainstTheBackendThatTheParentChose/the_declaration_is_valid_and_never_changes",
				"--- FAIL: TestRunAgainstTheBackendThatTheParentChose/a_created_sandbox_exists_and_does_not_run",
				"may be left on the backend:",
				"the backend did not answer in time",
				`the rule "Start makes a sandbox run, Stop stops it, and it can be started again" and the rules after it were not checked`,
			},
			rules: 2,
		},
		{
			backend: "declares shared folders for every second rule only",
			prints: []string{
				"--- FAIL: TestRunAgainstTheBackendThatTheParentChose/a_created_sandbox_exists_and_does_not_run",
				"want that newBackend returns backends that declare the same",
			},
		},
		{
			backend: "changes its description after its first declaration",
			prints: []string{
				"--- FAIL: TestRunAgainstTheBackendThatTheParentChose/the_declaration_is_valid_and_never_changes",
				"on the second call, want the same",
			},
		},
		{
			backend: "changes the capability list it already returned",
			prints: []string{
				"--- FAIL: TestRunAgainstTheBackendThatTheParentChose/the_declaration_is_valid_and_never_changes",
				"on the second call, want the same",
			},
		},
		{
			backend: "declares an invalid name after skipping the declaration rule",
			prints: []string{
				"--- SKIP: TestRunAgainstTheBackendThatTheParentChose/the_declaration_is_valid_and_never_changes",
				"--- FAIL: TestRunAgainstTheBackendThatTheParentChose/a_created_sandbox_exists_and_does_not_run",
				`the name "Invalid" of the backend`,
			},
		},
	} {
		t.Run(tc.backend, func(t *testing.T) {
			child := exec.Command(os.Args[0], "-test.run=^TestRunAgainstTheBackendThatTheParentChose$", "-test.v", "-test.count=1", "-contract-backend="+tc.backend)
			printed, err := child.CombinedOutput()
			if exited := (*exec.ExitError)(nil); err != nil && !errors.As(err, &exited) {
				t.Fatalf("run the test program again: %v", err)
			}

			if passed := err == nil; passed != tc.passes {
				t.Errorf("the suite passed: %v, want %v", passed, tc.passes)
			}
			for _, want := range tc.prints {
				if !strings.Contains(string(printed), want) {
					t.Errorf("the suite does not print %q", want)
				}
			}
			want := tc.rules
			if want == 0 {
				want = len(rules)
			}
			if got := strings.Count(string(printed), ruleSubtest); got != want {
				t.Errorf("the suite reports on %d rules, want %d", got, want)
			}
			if t.Failed() {
				t.Logf("the suite printed:\n%s", printed)
			}
		})
	}
}

// backendOfTheChild selects the case in the contract suite subprocess.
var backendOfTheChild = flag.String("contract-backend", "", "backend case for the contract suite test subprocess")

// TestRunAgainstTheBackendThatTheParentChose is no test of its own: it is
// the child of TestRunReportsWhatABackendDoes, and fails or passes as the
// suite does for the backend that test chose.
func TestRunAgainstTheBackendThatTheParentChose(t *testing.T) {
	if *backendOfTheChild == "" {
		t.Skip("runs only as the child of TestRunReportsWhatABackendDoes")
	}
	var rule atomic.Int64 // counts the rules, from 1
	newBackend, chosen := map[string]func(*testing.T) backend.Backend{
		"keeps the contract and shares folders": func(*testing.T) backend.Backend {
			return conforming()
		},
		"keeps the contract and shares no folders": func(*testing.T) backend.Backend {
			return fake.New("fake")
		},
		"starts a sandbox when it creates it": func(*testing.T) backend.Backend {
			b := conforming()
			return deviant{Backend: b, create: func(ctx context.Context, request backend.SandboxRequest) error {
				if err := b.Create(ctx, request); err != nil {
					return err
				}
				return b.Start(ctx, request.ID, scenarioName(request.ID))
			}}
		},
		"cannot delete a sandbox": func(*testing.T) backend.Backend {
			return deviant{Backend: conforming(), delete: func(context.Context, backend.ID, backend.SandboxName, backend.DeleteOptions) error { return errRefused }}
		},
		"does not answer when the clean-up deletes": func(t *testing.T) backend.Backend {
			cleanUpTimeout = 10 * time.Millisecond
			b := conforming()
			return deviant{Backend: b, delete: func(ctx context.Context, id backend.ID, expected backend.SandboxName, options backend.DeleteOptions) error {
				// Only the clean-up gives a call a deadline.
				if _, ofTheCleanUp := ctx.Deadline(); !ofTheCleanUp {
					return b.Delete(ctx, id, expected, options)
				}
				<-t.Context().Done()
				return nil
			}}
		},
		"declares shared folders for every second rule only": func(*testing.T) backend.Backend {
			if rule.Add(1)%2 == 0 {
				return fake.New("fake")
			}
			return conforming()
		},
		"changes its description after its first declaration": func(*testing.T) backend.Backend {
			return declaring(func(d backend.Declaration, call int64) backend.Declaration {
				if call > 1 {
					d.Description = "Changed description"
				}
				return d
			})(conforming())
		},
		"changes the capability list it already returned": func(*testing.T) backend.Backend {
			b := conforming()
			declaration := b.Declaration()
			called := false
			return deviant{Backend: b, declaration: func() backend.Declaration {
				if called {
					declaration.Capabilities[0] = backend.Capability("changed")
				}
				called = true
				return declaration
			}}
		},
		"declares an invalid name after skipping the declaration rule": func(t *testing.T) backend.Backend {
			if rule.Add(1) == 1 {
				t.Skip("skip the first rule")
			}
			return declaring(func(d backend.Declaration, _ int64) backend.Declaration {
				d.Name = "Invalid"
				return d
			})(conforming())
		},
	}[*backendOfTheChild]
	if !chosen {
		t.Fatalf("unknown backend case %q", *backendOfTheChild)
	}
	Run(t, newBackend)
}

// Without this test, a rule could join the suite without anything showing
// that it can fail.
func TestEveryRuleIsShownToFindABackendThatBreaksIt(t *testing.T) {
	for _, r := range rules {
		if !slices.ContainsFunc(deviations, func(d deviation) bool { return d.breaks == r.says }) {
			t.Errorf("no deviation breaks the rule %q; add one to deviations", r.says)
		}
	}
	for _, d := range deviations {
		if !slices.ContainsFunc(rules, func(r rule) bool { return r.says == d.breaks }) {
			t.Errorf("the deviation %q names the rule %q, which the suite does not have", d.does, d.breaks)
		}
	}
}

func TestContractSuiteReportsNothingForABackendThatKeepsTheContract(t *testing.T) {
	if got := breaches(t.Context(), func() backend.Backend { return conforming() }); len(got) != 0 {
		t.Errorf("for the fake backend, the suite reports the broken rules %q, want none", got)
	}
}

// breaches returns the rules that the backends newBackend returns break, as
// the sentences of the rules. It checks each rule independently against
// a new backend, skipping rules that do not apply to its declaration. A
// sandbox that may be left on the backend counts as a breach.
func breaches(ctx context.Context, newBackend func() backend.Backend) []string {
	var broken []string
	for _, r := range rules {
		b := newBackend()
		declaration := snapshotDeclaration(b)
		if !r.appliesTo(declaration) {
			continue
		}
		if err, left := checkedWithDeclaration(ctx, r, b, declaration); err != nil || left != nil {
			broken = append(broken, r.says)
		}
	}
	return broken
}

// checked checks the rule on b. It returns what the check returned and,
// apart from it, the sandboxes that may be left on the backend.
func checked(ctx context.Context, r rule, b backend.Backend) (err, left error) {
	return checkedWithDeclaration(ctx, r, b, snapshotDeclaration(b))
}

// checkedWithDeclaration runs a rule with the declaration already read
// for it, so there is no second read between selection and the check.
func checkedWithDeclaration(ctx context.Context, r rule, b backend.Backend, declaration backend.Declaration) (err, left error) {
	err = r.checkOn(ctx, b, declaration, func(mayBeLeft error) { left = mayBeLeft })
	return err, left
}

// ruleThatSays returns the rule of the suite with that sentence.
func ruleThatSays(t *testing.T, says string) rule {
	t.Helper()
	i := slices.IndexFunc(rules, func(r rule) bool { return r.says == says })
	if i < 0 {
		t.Fatalf("the suite has no rule that says %q", says)
	}
	return rules[i]
}

// conforming returns a backend that keeps the contract.
func conforming() *fake.Backend {
	return fake.New("fake", backend.CanShareFolders)
}

// deviant is a backend with single operations replaced. An operation that is
// not replaced is the one of the embedded backend.
type deviant struct {
	backend.Backend
	declaration func() backend.Declaration
	create      func(ctx context.Context, request backend.SandboxRequest) error
	start, stop func(ctx context.Context, id backend.ID) error
	delete      func(ctx context.Context, id backend.ID, expected backend.SandboxName, options backend.DeleteOptions) error
	status      func(ctx context.Context, id backend.ID) (backend.Status, error)
}

func (d deviant) Declaration() backend.Declaration {
	if d.declaration != nil {
		return d.declaration()
	}
	return d.Backend.Declaration()
}

func (d deviant) Create(ctx context.Context, request backend.SandboxRequest) error {
	if d.create != nil {
		return d.create(ctx, request)
	}
	return d.Backend.Create(ctx, request)
}

func (d deviant) Start(ctx context.Context, id backend.ID, expected backend.SandboxName) error {
	if d.start != nil {
		return d.start(ctx, id)
	}
	return d.Backend.Start(ctx, id, expected)
}

func (d deviant) Stop(ctx context.Context, id backend.ID, expected backend.SandboxName) error {
	if d.stop != nil {
		return d.stop(ctx, id)
	}
	return d.Backend.Stop(ctx, id, expected)
}

func (d deviant) Delete(ctx context.Context, id backend.ID, expected backend.SandboxName, options backend.DeleteOptions) error {
	if d.delete != nil {
		return d.delete(ctx, id, expected, options)
	}
	return d.Backend.Delete(ctx, id, expected, options)
}

func (d deviant) Status(ctx context.Context, id backend.ID) (backend.Status, error) {
	if d.status != nil {
		return d.status(ctx, id)
	}
	return d.Backend.Status(ctx, id)
}

// allWritable returns the folders, each marked writable.
func allWritable(folders []backend.SharedFolder) []backend.SharedFolder {
	writable := slices.Clone(folders)
	for i := range writable {
		writable[i].Writable = true
	}
	return writable
}

// renaming returns a deviation that knows a sandbox by what rename makes of
// its identifier. An identifier that is not valid stays as it is, so that
// the backend still refuses it.
func renaming(rename func(backend.ID) backend.ID) func(*fake.Backend) backend.Backend {
	return func(b *fake.Backend) backend.Backend {
		known := func(id backend.ID) backend.ID {
			if id.Validate() != nil {
				return id
			}
			return rename(id)
		}
		return deviant{
			Backend: b,
			create: func(ctx context.Context, request backend.SandboxRequest) error {
				request.ID = known(request.ID)
				return b.Create(ctx, request)
			},
			start: func(ctx context.Context, id backend.ID) error {
				return b.Start(ctx, known(id), scenarioName(known(id)))
			},
			stop: func(ctx context.Context, id backend.ID) error { return b.Stop(ctx, known(id), scenarioName(known(id))) },
			delete: func(ctx context.Context, id backend.ID, expected backend.SandboxName, options backend.DeleteOptions) error {
				return b.Delete(ctx, known(id), expected, options)
			},
			status: func(ctx context.Context, id backend.ID) (backend.Status, error) { return b.Status(ctx, known(id)) },
		}
	}
}

// declaring returns a deviation that declares what change makes of the
// declaration of the fake backend. call counts the calls of Declaration,
// from 1.
func declaring(change func(d backend.Declaration, call int64) backend.Declaration) func(*fake.Backend) backend.Backend {
	return func(b *fake.Backend) backend.Backend {
		var calls atomic.Int64
		return deviant{Backend: b, declaration: func() backend.Declaration {
			return change(b.Declaration(), calls.Add(1))
		}}
	}
}

// withNetwork returns a deviation that reports the network that network
// returns for the status of the fake backend.
func withNetwork(network func(backend.Status) backend.Network) func(*fake.Backend) backend.Backend {
	return func(b *fake.Backend) backend.Backend {
		return deviant{Backend: b, status: func(ctx context.Context, id backend.ID) (backend.Status, error) {
			status, err := b.Status(ctx, id)
			if err == nil {
				status.Network = network(status)
			}
			return status, err
		}}
	}
}

// ignore returns nil in place of an error that is unwanted.
func ignore(err, unwanted error) error {
	if errors.Is(err, unwanted) {
		return nil
	}
	return err
}

// created remembers the sandboxes that were created through record.
type created struct {
	mu   sync.Mutex
	list []backend.ID
}

// record returns a Create that creates on b and remembers the sandbox.
func (c *created) record(b backend.Backend) func(ctx context.Context, request backend.SandboxRequest) error {
	return func(ctx context.Context, request backend.SandboxRequest) error {
		err := b.Create(ctx, request)
		if err == nil {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.list = append(c.list, request.ID)
		}
		return err
	}
}

func (c *created) ids() []backend.ID {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.list)
}
