package cli

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
	"github.com/grauzone-labs/prompt-jail/internal/terminal"
)

// backendRegistration puts the adapter's checks alongside its declaration.
// DefaultSetupOn is the operating system where setup selects it by default.
// DocumentationURL points to the official guide shown when no checks exist.
type backendRegistration struct {
	backend.Declaration
	Prerequisites    []backend.PrerequisiteCheck
	DefaultSetupOn   setupDefault
	DocumentationURL string
}

type setupDefault struct {
	goos  string
	label string
}

// knownBackends registers the three phase 1 backends in the order in which
// their adapters are built (ADR 0011). Each entry holds the declaration,
// its documentation and checks, and any operating system that selects it by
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
			DocumentationURL: "https://podman.io/docs/installation",
			DefaultSetupOn:   setupDefault{goos: "linux", label: "Linux"},
		},
		{
			Declaration: backend.Declaration{
				Name:         "wslc",
				Description:  "WSL Containers on Windows 11",
				Capabilities: []backend.Capability{backend.CanShareFolders},
			},
			DocumentationURL: "https://learn.microsoft.com/en-us/windows/wsl/wsl-container",
			DefaultSetupOn:   setupDefault{goos: "windows", label: "Windows"},
		},
		{
			Declaration: backend.Declaration{
				Name:        "proxmox",
				Description: "LXC containers on a Proxmox VE server",
			},
			DocumentationURL: "https://www.proxmox.com/en/products/proxmox-virtual-environment/requirements",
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
	return backendRegistration{}, newUsageError(cmd, "unknown backend %q. %s", name, backendNamesHint)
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

func newBackendCommand(options *globalOptions, registry prerequisiteRegistry) *cobra.Command {
	cmd := commandGroup(&cobra.Command{
		Use:   "backend [command] [options]",
		Short: "Commands about the backends, the technologies that run sandboxes",
		Long: `Commands about the backends that prompt-jail knows.

` + whatABackendIs,
		Example: `  # Show backend capabilities and readiness
  prompt-jail backend list`,
	})
	cmd.AddCommand(newBackendListCommand(options, registry))
	return cmd
}

func newBackendListCommand(options *globalOptions, registry prerequisiteRegistry) *cobra.Command {
	return readOnly(&cobra.Command{
		Use:   "list [options]",
		Short: "Show backend capabilities and readiness",
		Long: `Show what each backend can do and check its prerequisites.

` + whatABackendIs + `

Backends differ in what they can do. A capability is something a backend can
do, such as sharing a folder from your workstation with a sandbox. Your
workstation is the machine you run prompt-jail on. The list has one column
for every capability: "yes" where the backend has it, "no" where it does not.
Below the list, every capability is explained.

Readiness includes the shared workstation checks and the backend's checks.

  ready        All checks passed.
  needs setup  A prerequisite is missing or outdated.
  unknown      A check reported ERROR or the backend has no checks of its own.

An ERROR result takes precedence over missing or outdated prerequisites.
The command exits 0 for all three results. When no backend is ready,
the last line in text mode points to setup for the default backend, or
to doctor on systems without a default. When the suggested command
has no checks to run, the line points to its help.

With --output json, "backends" lists each backend's "name", "description",
"capabilities" and "readiness" ("ready", "needs_setup" or "unknown").`,
		Example: `  # Show backend capabilities and readiness
  prompt-jail backend list

  # The same through the short alias, as JSON for scripts
  pjail backend list --output json`,
		Args: noArguments,
		RunE: func(cmd *cobra.Command, args []string) error {
			return options.print(cmd.OutOrStdout(), registry.listBackends(cmd.Context(), runtime.GOOS))
		},
	})
}

// backendListResult reports the backends that prompt-jail knows.
type backendListResult struct {
	Backends      []listedBackend `json:"backends"`
	readinessNote string
	hint          string
}

// listedBackend is one backend in a backendListResult.
type listedBackend struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// Capabilities are the capabilities the backend has, in the order of
	// backend.KnownCapabilities. It is never nil, so that the JSON form of a
	// backend without capabilities is [] and not null.
	Capabilities []backend.Capability `json:"capabilities"`
	Readiness    backendReadiness     `json:"readiness"`
}

// backendReadiness summarizes the backend and shared prerequisite findings.
type backendReadiness string

const (
	readinessReady      backendReadiness = "ready"
	readinessNeedsSetup backendReadiness = "needs_setup"
	readinessUnknown    backendReadiness = "unknown"
)

func (r backendReadiness) text() string {
	if r == readinessNeedsSetup {
		return "needs setup"
	}
	return string(r)
}

// A backend without its own checks cannot be declared ready on shared
// findings alone. An ERROR also takes precedence over known gaps.
func readiness(shared, checks prerequisiteFindings) backendReadiness {
	if len(checks) == 0 || shared.inspectionFailure() != nil || checks.inspectionFailure() != nil {
		return readinessUnknown
	}
	if slices.ContainsFunc(shared, prerequisiteFinding.unmet) || slices.ContainsFunc(checks, prerequisiteFinding.unmet) {
		return readinessNeedsSetup
	}
	return readinessReady
}

// listBackends pairs the declarations with their findings in registry order.
func (registry prerequisiteRegistry) listBackends(ctx context.Context, operatingSystem string) backendListResult {
	report := registry.inspect(ctx, registry.backends)
	result := backendListResult{Backends: []listedBackend{}}
	anyReady := false
	for i, declared := range registry.backends {
		listed := listedBackend{
			Name:         declared.Name,
			Readiness:    readiness(report.Shared, report.Backends[i].Checks),
			Description:  declared.Description,
			Capabilities: []backend.Capability{},
		}
		for _, capability := range backend.KnownCapabilities() {
			if declared.Has(capability) {
				listed.Capabilities = append(listed.Capabilities, capability)
			}
		}
		anyReady = anyReady || listed.Readiness == readinessReady
		result.Backends = append(result.Backends, listed)
	}
	if !anyReady {
		result.readinessNote, result.hint = readinessHint(registry, operatingSystem)
	}
	return result
}

// readinessHint gives the last line to show when no backend is ready.
// If the suggested command has no checks, also explain the missing checks
// beside the table and point the user to the command's help.
func readinessHint(registry prerequisiteRegistry, operatingSystem string) (note, hint string) {
	selected, hasDefault := defaultSetupBackend(registry.backends, operatingSystem)
	command := "prompt-jail doctor"
	if hasDefault {
		command = backendCommand("setup", selected.Name)
	}
	switch {
	case !registry.hasChecks(registry.backends...):
		return noChecksReadiness, noChecksGuidance(command)
	case !hasDefault:
		return "", fmt.Sprintf("Run %q to check prerequisites.", command)
	case !registry.hasChecks(selected):
		return noChecksForBackend(selected.Name), noChecksGuidance(command)
	case len(selected.Prerequisites) == 0:
		return "", fmt.Sprintf("Run %q to review and apply shared fixes only.", command)
	default:
		return "", fmt.Sprintf("Run %q to review and apply fixes.", command)
	}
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
	fmt.Fprintln(table, "\tREADINESS")
	for _, listed := range r.Backends {
		fmt.Fprint(table, terminal.Line(listed.Name), "\t", terminal.Line(listed.Description))
		for _, capability := range backend.KnownCapabilities() {
			fmt.Fprint(table, "\t", yesOrNo(slices.Contains(listed.Capabilities, capability)))
		}
		fmt.Fprintln(table, "\t"+listed.Readiness.text())
	}
	table.Flush()
	if r.readinessNote != "" {
		b.WriteString("\n" + terminal.Line(r.readinessNote) + "\n")
	}

	b.WriteString("\nCapabilities:\n")
	meanings := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	for _, capability := range backend.KnownCapabilities() {
		fmt.Fprintf(meanings, "  %s\t%s\n", capability, capabilityMeaning[capability])
	}
	meanings.Flush()

	if r.hint != "" {
		b.WriteString("\n" + terminal.Line(r.hint))
	}
	return b.String()
}

func yesOrNo(yes bool) string {
	if yes {
		return "yes"
	}
	return "no"
}
