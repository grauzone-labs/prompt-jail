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
// DocumentationURL points to the vendor's instructions for manual checks.
// DefaultSetupOn is the operating system where setup selects it by default.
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
// its prerequisite checks and the systems where setup selects it by default.
// The two backends that run sandboxes on the workstation can share a
// folder from it. A Proxmox server is another machine. The backend names
// come from the concept document.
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
			DefaultSetupOn:   setupDefault{goos: "linux", label: "Linux"},
			DocumentationURL: "https://podman.io/docs/installation",
		},
		{
			Declaration: backend.Declaration{
				Name:         "wslc",
				Description:  "WSL Containers on Windows 11",
				Capabilities: []backend.Capability{backend.CanShareFolders},
			},
			DefaultSetupOn:   setupDefault{goos: "windows", label: "Windows"},
			DocumentationURL: "https://learn.microsoft.com/en-us/windows/wsl/wsl-container",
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

// backendNamesHelp connects each --backend value to its software and platform.
func backendNamesHelp(backends []backendRegistration) string {
	if len(backends) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\nBackend names and vendor documentation:")
	for _, registered := range backends {
		fmt.Fprintf(&b, "\n  %-8s %s", terminal.Line(registered.Name), terminal.Line(registered.Description))
		if registered.DocumentationURL != "" {
			fmt.Fprintf(&b, "\n    %s", terminal.Line(registered.DocumentationURL))
		}
	}
	return b.String()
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
Use the first matching result below.

  unknown      A check reported ERROR or the backend has no checks of its own.
  needs setup  A prerequisite is missing or outdated.
  ready        All checks passed.

The list exits 0 for all three results. When no backend is ready, the last
line names setup for the default backend or doctor if there is no default.
If that command cannot run checks, the last line says so. Shared checks
can still run when a backend has no checks of its own.` + manualChecksHelp + `

With --output json, "backends" lists each backend's "name", "description",
"capabilities" and "readiness" ("ready", "needs_setup" or "unknown").` + backendNamesHelp(registry.backends),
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
	Backends []listedBackend `json:"backends"`
	hints    readinessHints
	note     string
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

// readiness treats missing backend checks and ERROR results as unknown,
// even when a shared prerequisite is missing or outdated.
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
	result.note = registry.readinessNote()
	if !anyReady {
		result.hints = registry.readinessHints(operatingSystem)
	}
	return result
}

type readinessHints struct {
	manual  string // By the table, for prerequisites the CLI cannot check.
	command string // The last line names setup or doctor without --help.
}

// readinessHints keeps manual guidance alongside any applicable shared
// checks when a selected backend has no checks of its own.
func (registry prerequisiteRegistry) readinessHints(operatingSystem string) readinessHints {
	selected := registry.backends
	command, purpose := "prompt-jail doctor", "check prerequisites"
	if b, ok := defaultSetupBackend(selected, operatingSystem); ok {
		selected = []backendRegistration{b}
		command, purpose = backendCommand("setup", b.Name), "review available fixes"
	}

	var hints readinessHints
	if registry.hasApplicableChecks(selected...) {
		hints.command = fmt.Sprintf("Run %q to %s.", command, purpose)
	} else {
		hints.command = fmt.Sprintf("%q cannot run checks in this version.", command)
	}
	if len(selected) == 0 || slices.ContainsFunc(selected, func(b backendRegistration) bool { return !b.hasOwnChecks() }) {
		hints.manual = fmt.Sprintf("For manual checks, run %q.", helpCommand("prompt-jail backend list"))
	}
	return hints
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
	if r.note != "" || r.hints.manual != "" {
		b.WriteByte('\n')
	}
	for _, line := range []string{r.note, r.hints.manual} {
		if line != "" {
			fmt.Fprintln(&b, terminal.Line(line))
		}
	}
	b.WriteString("\nCapabilities:\n")
	meanings := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	for _, capability := range backend.KnownCapabilities() {
		fmt.Fprintf(meanings, "  %s\t%s\n", capability, capabilityMeaning[capability])
	}
	meanings.Flush()

	if r.hints.command != "" {
		b.WriteString("\n" + terminal.Line(r.hints.command))
	}
	return b.String()
}

func yesOrNo(yes bool) string {
	if yes {
		return "yes"
	}
	return "no"
}
