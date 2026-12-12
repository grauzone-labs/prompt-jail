package cli

import (
	"fmt"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
	"github.com/grauzone-labs/prompt-jail/internal/terminal"
)

// backendRegistration pairs a declaration with its optional adapter and checks.
// DefaultSetupOn is the operating system where setup selects it by default.
type backendRegistration struct {
	backend.Declaration
	Adapter        backend.Backend
	Prerequisites  []backend.PrerequisiteCheck
	DefaultSetupOn setupDefault
}

type setupDefault struct {
	goos  string
	label string
}

// knownBackends registers the three phase 1 backends in the order in which
// their adapters are built (ADR 0011). Each entry holds the declaration,
// its prerequisite checks, and any operating system that selects it by
// default in setup. The two backends that run sandboxes on the workstation
// can share a folder from it. A Proxmox server is another machine. The
// backend names come from the concept document.
//
// No adapter exists yet, so the declarations stand here. An adapter brings
// its declaration with it: when one is built, this list takes the
// declaration from the adapter. The list is the same on every operating
// system. An adapter that is built for one operating system only therefore
// keeps its declaration in a file of its package that is built for all of
// them.
func knownBackends() []backendRegistration {
	return []backendRegistration{
		{
			Declaration: backend.Declaration{
				Name:         "podman",
				Description:  "Podman on Linux",
				Capabilities: []backend.Capability{backend.CanShareFolders},
			},
			DefaultSetupOn: setupDefault{goos: "linux", label: "Linux"},
		},
		{
			Declaration: backend.Declaration{
				Name:         "wslc",
				Description:  "WSL Containers on Windows 11",
				Capabilities: []backend.Capability{backend.CanShareFolders},
			},
			DefaultSetupOn: setupDefault{goos: "windows", label: "Windows"},
		},
		{
			Declaration: backend.Declaration{
				Name:        "proxmox",
				Description: "LXC containers on a Proxmox VE server",
			},
		},
	}
}

// sharedPrerequisites is where shared workstation checks are registered.
func sharedPrerequisites() []backend.PrerequisiteCheck { return nil }

const backendNamesHint = `Run "prompt-jail backend list" for available names`

func namedBackend(cmd *cobra.Command, backends []backendRegistration, name string) (backendRegistration, error) {
	for _, registered := range backends {
		if registered.Name == name {
			return registered, nil
		}
	}
	return backendRegistration{}, newUsageError(cmd, "unknown backend %q. %s.", name, backendNamesHint)
}

func backendNamesHelp(backends []backendRegistration) string {
	names := make([]string, 0, len(backends))
	for _, registered := range backends {
		names = append(names, registered.Name)
	}
	return "\n\nBackend names: " + strings.Join(names, ", ") + "."
}

// capabilityMeaning says for a user, in one short sentence, what a backend
// with a capability can do. "backend list" shows the sentence beside the
// name of the capability, on a line of at most 80 characters. A test fails
// for a known capability without a sentence.
var capabilityMeaning = map[backend.Capability]string{
	backend.CanShareFolders: "Can share a folder from your workstation with a sandbox.",
}

// whatABackendIs explains the word in the help of the backend commands.
const whatABackendIs = `A backend is a technology that runs sandboxes, such as Podman on Linux or LXC
containers on a Proxmox VE server. You use prompt-jail with the same commands
on every backend and need not know how a backend works.`

// notAboutThisWorkstation ends the result of "backend list", so that nobody
// takes the list for what they can use.
const notAboutThisWorkstation = `This early version of prompt-jail cannot create a sandbox on any backend yet.
The list does not say which backends you can use from your workstation.`

func newBackendCommand(options *globalOptions, registry prerequisiteRegistry) *cobra.Command {
	cmd := commandGroup(&cobra.Command{
		Use:   "backend [command] [options]",
		Short: "Commands about the backends, the technologies that run sandboxes",
		Long: `Commands about the backends that prompt-jail knows.

` + whatABackendIs,
		Example: `  # Show each backend with its capabilities
  prompt-jail backend list`,
	})
	cmd.AddCommand(newBackendListCommand(options, registry))
	return cmd
}

func newBackendListCommand(options *globalOptions, registry prerequisiteRegistry) *cobra.Command {
	return readOnly(&cobra.Command{
		Use:   "list [options]",
		Short: "Show each backend with its capabilities",
		Long: `Show each backend that prompt-jail knows, with its capabilities.

` + whatABackendIs + `

Backends differ in what they can do. A capability is something a backend can
do, such as sharing a folder from your workstation with a sandbox. Your
workstation is the machine you run prompt-jail on. The list has one column
for every capability: "yes" where the backend has it, "no" where it does not.
Below the list, every capability is explained.

With --output json, the result has one key, "backends": a list that holds,
for every backend, its "name", its "description" and its "capabilities", the
names of the capabilities it has.

` + notAboutThisWorkstation,
		Example: `  # Show each backend with its capabilities
  prompt-jail backend list

  # The same through the short alias, as JSON for scripts
  pjail backend list --output json`,
		Args: noArguments,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := registry.validateRegistrations(registry.backends); err != nil {
				return err
			}
			backends := make([]backend.Declaration, 0, len(registry.backends))
			for _, registered := range registry.backends {
				backends = append(backends, registered.Declaration)
			}
			return options.print(cmd.OutOrStdout(), newBackendListResult(backends))
		},
	})
}

// backendListResult reports the backends that prompt-jail knows.
type backendListResult struct {
	Backends []listedBackend `json:"backends"`
}

// listedBackend is one backend in a backendListResult.
type listedBackend struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// Capabilities are the capabilities the backend has, in the order of
	// backend.KnownCapabilities. It is never nil, so that the JSON form of a
	// backend without capabilities is [] and not null.
	Capabilities []backend.Capability `json:"capabilities"`
}

func newBackendListResult(backends []backend.Declaration) backendListResult {
	result := backendListResult{Backends: []listedBackend{}}
	for _, declared := range backends {
		listed := listedBackend{
			Name:         declared.Name,
			Description:  declared.Description,
			Capabilities: []backend.Capability{},
		}
		for _, capability := range backend.KnownCapabilities() {
			if declared.Has(capability) {
				listed.Capabilities = append(listed.Capabilities, capability)
			}
		}
		result.Backends = append(result.Backends, listed)
	}
	return result
}

// text lays out a table with one line for every backend and one column for
// every known capability, and explains the capabilities below it. The names
// and descriptions pass through terminal.Line, like every value that a
// result puts on a line: the result does not ask where a declaration came
// from.
func (r backendListResult) text() string {
	var b strings.Builder
	// Columns are padded with spaces to the width of their longest cell and
	// two more.
	table := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	fmt.Fprint(table, "BACKEND\tDESCRIPTION")
	for _, capability := range backend.KnownCapabilities() {
		fmt.Fprint(table, "\t", strings.ToUpper(string(capability)))
	}
	fmt.Fprintln(table)
	for _, listed := range r.Backends {
		fmt.Fprint(table, terminal.Line(listed.Name), "\t", terminal.Line(listed.Description))
		for _, capability := range backend.KnownCapabilities() {
			fmt.Fprint(table, "\t", yesOrNo(slices.Contains(listed.Capabilities, capability)))
		}
		fmt.Fprintln(table)
	}
	table.Flush()

	b.WriteString("\nCapabilities:\n")
	meanings := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	for _, capability := range backend.KnownCapabilities() {
		fmt.Fprintf(meanings, "  %s\t%s\n", capability, capabilityMeaning[capability])
	}
	meanings.Flush()

	b.WriteString("\n" + notAboutThisWorkstation)
	return b.String()
}

func yesOrNo(yes bool) string {
	if yes {
		return "yes"
	}
	return "no"
}
