package cli

import (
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

Use agent list --available to see the catalogue. This command does not
list installed agents.`,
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

func newCatalogueListCommand(options *globalOptions, kind definition.Kind, usePrefix string) *cobra.Command {
	example := fmt.Sprintf("  prompt-jail %s %s", kind, usePrefix)
	loadOptions := catalogue.Options{AllowFallback: true}
	list := readOnly(&cobra.Command{
		Use:   usePrefix + " [options]",
		Short: fmt.Sprintf("List %ss available in the catalogue", kind),
		Long: fmt.Sprintf(`List %ss from the verified catalogue of component definitions.

The result shows the catalogue version and source, then the name, version
and description of each %s. Use --offline to list the signed copy in the
program (the embedded baseline). Builds without a catalogue server always
use this copy.

The command warns on stderr and uses the baseline if the server or proxy
is unreachable or the connection closes, resets or times out before a
reply. Connecting, negotiating TLS and waiting for headers each have a
five-second limit. HTTP 5xx from the server or 502, 503 or 504 from a
proxy opening the connection also trigger fallback.

A certificate error, proxy denial, redirect, HTTP 4xx or incomplete
response body stops the command with exit code 1. The request has a
one-minute limit. Verification failures also stop the command,
including a version older than the baseline or different content at the
same version.

With --output json, the result has "source", "catalogue_version",
"server_configured", "fallback" and "%ss". Only an automatic fallback
sets "fallback" to true.`, kind, kind, kind),
		Example: example + "\n" + example + " --output json\n" + example + " --offline",
		RunE: func(cmd *cobra.Command, args []string) error {
			revision, err := catalogue.Load(cmd.Context(), loadOptions)
			if err != nil {
				return catalogueError(err)
			}
			info := catalogueInfoFor(revision)
			if info.Fallback {
				printWarning(cmd.ErrOrStderr(), "the catalogue server is unavailable. Using the embedded baseline, which may be out of date.")
			}
			items := listComponents(revision, kind)
			switch kind {
			case definition.KindAgent:
				return options.print(cmd.OutOrStdout(), agentListResult{info, items})
			case definition.KindModule:
				return options.print(cmd.OutOrStdout(), moduleListResult{info, items})
			default:
				return fmt.Errorf("cannot list catalogue components of kind %q", kind)
			}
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

type catalogueInfo struct {
	Source           string `json:"source"`
	CatalogueVersion uint64 `json:"catalogue_version"`
	ServerConfigured bool   `json:"server_configured"`
	Fallback         bool   `json:"fallback"`
}

func catalogueInfoFor(revision catalogue.Revision) catalogueInfo {
	source := revision.Source()
	info := catalogueInfo{
		Source:           "embedded",
		CatalogueVersion: revision.Version(),
		ServerConfigured: source != catalogue.Unconfigured,
		Fallback:         source == catalogue.Fallback,
	}
	if source == catalogue.Remote {
		info.Source = "remote"
	}
	return info
}

func listComponents(revision catalogue.Revision, kind definition.Kind) []listedComponent {
	items := revision.List(kind)
	list := make([]listedComponent, len(items))
	for i, item := range items {
		list[i] = listedComponent(item)
	}
	return list
}

type agentListResult struct {
	catalogueInfo
	Agents []listedComponent `json:"agents"`
}

func (r agentListResult) text() string { return r.listText("agents", r.Agents) }

type moduleListResult struct {
	catalogueInfo
	Modules []listedComponent `json:"modules"`
}

func (r moduleListResult) text() string { return r.listText("modules", r.Modules) }

func (r catalogueInfo) listText(kind string, components []listedComponent) string {
	var b strings.Builder
	source := "verified download from the catalogue server"
	if r.Source == "embedded" {
		source = "embedded baseline"
	}
	fmt.Fprintf(&b, "Catalogue version %d (%s)\n\n", r.CatalogueVersion, source)
	if len(components) == 0 {
		fmt.Fprintf(&b, "No %s in this catalogue.", kind)
		if !r.ServerConfigured {
			b.WriteString("\nThis build has no catalogue server configured and lists only the embedded baseline.")
		}
		return b.String()
	}
	table := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "NAME\tVERSION\tDESCRIPTION")
	for _, c := range components {
		fmt.Fprintf(table, "%s\t%s\t%s\n", terminal.Line(c.Name), terminal.Line(c.Version), terminal.Line(c.Description))
	}
	table.Flush()
	return strings.TrimSuffix(b.String(), "\n")
}
