package cli

import (
	json "encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/grauzone-labs/prompt-jail/internal/catalogue"
	"github.com/grauzone-labs/prompt-jail/internal/definition"
	"github.com/grauzone-labs/prompt-jail/internal/terminal"
)

func newAgentCommand(options *globalOptions) *cobra.Command {
	cmd := commandGroup(&cobra.Command{
		Use:   "agent [command] [options]",
		Short: "Commands about AI coding agents",
		Long: `An agent is an AI coding program that runs in a sandbox.

Use agent list --available to see the catalogue. This command does not list installed agents.`,
		Example: "  prompt-jail agent list --available",
	})
	list := newCatalogueListCommand(options, definition.KindAgent, "list --available")
	var available bool
	list.Flags().BoolVar(&available, "available", false, "List agents available in the catalogue")
	list.Args = func(cmd *cobra.Command, args []string) error {
		if err := noArguments(cmd, args); err != nil {
			return err
		}
		if !available {
			return newUsageError(cmd, "agent list requires --available because it currently lists only catalogue entries")
		}
		return nil
	}
	cmd.AddCommand(list)
	return cmd
}

func newModuleCommand(options *globalOptions) *cobra.Command {
	cmd := commandGroup(&cobra.Command{
		Use:     "module [command] [options]",
		Short:   "Commands about modules, ready-made sets of sandbox software",
		Long:    "A module is a set of software for one kind of work, such as Python.",
		Example: "  prompt-jail module list",
	})
	list := newCatalogueListCommand(options, definition.KindModule, "list")
	list.Args = noArguments
	cmd.AddCommand(list)
	return cmd
}

func newCatalogueListCommand(options *globalOptions, kind definition.Kind, syntax string) *cobra.Command {
	example := fmt.Sprintf("  prompt-jail %s %s", kind, syntax)
	var loadOptions catalogue.Options
	list := readOnly(&cobra.Command{
		Use:   syntax + " [options]",
		Short: fmt.Sprintf("List %ss available in the catalogue", kind),
		Long: fmt.Sprintf(`List %ss from the verified catalogue of component definitions.

The result shows the catalogue version and source, then the name, version
and description of each %s. Use --offline to list the signed copy in the
program (the embedded baseline). Builds without a catalogue server always
use this copy.

The command warns on stderr and uses the baseline if the server or proxy
is unreachable, the connection closes or resets before a reply, or the
response headers take over five seconds. The same applies to HTTP 5xx
from the server or 502, 503 or 504 from a proxy opening the connection.

A certificate error, proxy denial, redirect, HTTP 4xx or incomplete
response body stops the command with exit code 1. The entire
request has a one-minute limit. Verification failures also stop the command,
including a version older than the baseline or different content at the
same version. See docs/catalogue.md for details.

With --output json, the result has "source", "catalogue_version",
"server_configured", "fallback" and "%ss". Only an automatic fallback
sets "fallback" to true.`, kind, kind, kind),
		Example: example + "\n" + example + " --output json\n" + example + " --offline",
		RunE: func(cmd *cobra.Command, args []string) error {
			revision, err := catalogue.Load(cmd.Context(), loadOptions)
			if err != nil {
				return catalogueError(err)
			}
			if revision.Source() == catalogue.Fallback {
				printWarning(cmd.ErrOrStderr(), "the catalogue server is unavailable. Using the embedded baseline, which may be out of date.")
			}
			return options.print(cmd.OutOrStdout(), newCatalogueListResult(kind, revision))
		},
	})
	list.Flags().BoolVar(&loadOptions.Offline, "offline", false, "Use the embedded baseline without contacting the catalogue server")
	return list
}

func catalogueError(err error) error {
	report := &detailedError{summary: err.Error()}
	var invalid *catalogue.InvalidDefinition
	if errors.As(err, &invalid) {
		summary := fmt.Sprintf("%s (%s reported):", err, counted(len(invalid.Problems), "problem"))
		report = definitionProblems(summary, invalid.Problems)
	}
	if errors.Is(err, catalogue.ErrConnection) {
		report.details = append(report.details, "Check your network and proxy settings")
	}
	if errors.Is(err, catalogue.ErrRemote) {
		report.details = append(report.details, "Retry with --offline to use the verified embedded baseline")
	}
	return report
}

type listedComponent struct {
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description"`
}

type catalogueListResult struct {
	source     catalogue.Source
	version    uint64
	kind       definition.Kind
	components []listedComponent
}

func newCatalogueListResult(kind definition.Kind, revision catalogue.Revision) catalogueListResult {
	r := catalogueListResult{
		source: revision.Source(), version: revision.Version(), kind: kind,
	}
	for _, item := range revision.List(kind) {
		r.components = append(r.components, listedComponent(item))
	}
	return r
}

// MarshalJSON names the list after its kind ("agents" or "modules").
// JSON v2 writes an empty slice as [], including for an empty baseline.
func (r catalogueListResult) MarshalJSON() ([]byte, error) {
	source := "embedded"
	if r.source == catalogue.Remote {
		source = "remote"
	}
	return json.Marshal(struct {
		Source           string                       `json:"source"`
		CatalogueVersion uint64                       `json:"catalogue_version"`
		ServerConfigured bool                         `json:"server_configured"`
		Fallback         bool                         `json:"fallback"`
		List             map[string][]listedComponent `json:",embed"`
	}{
		Source:           source,
		CatalogueVersion: r.version,
		ServerConfigured: r.source != catalogue.Unconfigured,
		Fallback:         r.source == catalogue.Fallback,
		List:             map[string][]listedComponent{string(r.kind) + "s": r.components},
	})
}

func (r catalogueListResult) text() string {
	var b strings.Builder
	source := "verified download from the catalogue server"
	if r.source != catalogue.Remote {
		source = "embedded baseline"
	}
	fmt.Fprintf(&b, "Catalogue version %d (%s)\n\n", r.version, source)
	if len(r.components) == 0 {
		fmt.Fprintf(&b, "No %ss in this catalogue.", r.kind)
		if r.source == catalogue.Unconfigured {
			b.WriteString("\nThis build has no catalogue server configured and lists only the embedded baseline.")
		}
		return b.String()
	}
	table := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "NAME\tVERSION\tDESCRIPTION")
	for _, c := range r.components {
		fmt.Fprintf(table, "%s\t%s\t%s\n", terminal.Line(c.Name), terminal.Line(c.Version), terminal.Line(c.Description))
	}
	table.Flush()
	return strings.TrimSuffix(b.String(), "\n")
}
