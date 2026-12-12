package cli

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/grauzone-labs/prompt-jail/internal/catalogue"
	"github.com/grauzone-labs/prompt-jail/internal/definition"
	"github.com/grauzone-labs/prompt-jail/internal/terminal"
)

// As with definitionGuide, release builds should link to the tagged guide (#57).
const catalogueGuide = "https://github.com/grauzone-labs/prompt-jail/blob/main/docs/catalogue.md#troubleshooting-downloads"

func newAgentCommand(options *globalOptions) *cobra.Command {
	cmd := commandGroup(&cobra.Command{
		Use:   "agent [command] [options]",
		Short: "Commands about AI coding agents",
		Long: `An agent is an AI coding program that runs in a sandbox.

Use prompt-jail agent list --available to see the catalogue.
The CLI does not yet list installed agents.`,
		Example: "  prompt-jail agent list --available",
	})
	list := newCatalogueListCommand(options, definition.KindAgent, "list --available")
	var available bool
	list.Flags().BoolVar(&available, "available", false, "List agents available in the catalogue (required)")
	checkArgs := list.Args
	list.Args = func(cmd *cobra.Command, args []string) error {
		if err := checkArgs(cmd, args); err != nil {
			return err
		}
		if !available {
			return newUsageError(cmd, `agent list requires --available. Run "prompt-jail agent list --available" to see the catalogue.`)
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
	cmd.AddCommand(list)
	return cmd
}

func newCatalogueListCommand(options *globalOptions, kind definition.Kind, listUsage string) *cobra.Command {
	example := fmt.Sprintf("  prompt-jail %s %s", kind, listUsage)
	loadOptions := catalogue.Options{AllowFallback: true}
	list := readOnly(&cobra.Command{
		Use:   listUsage + " [options]",
		Args:  noArguments,
		Short: fmt.Sprintf("List %ss available in the catalogue", kind),
		Long: fmt.Sprintf(`List available %ss from the verified catalogue.
Source builds say "no catalogue server configured" and use the embedded
baseline. Configured builds download the catalogue unless you use --offline.

If a hostname lookup or connection attempt fails, or the connection closes
or times out before a reply, the CLI shows the possibly outdated baseline.
Text mode warns on stderr. JSON sets "fallback" to true and leaves stderr
empty. Other failures, such as HTTP and certificate errors, stop the command.

Troubleshooting and who to contact
%s`, kind, catalogueGuide),
		Example: example + "\n" + example + " --output json\n" + example + " --offline",
		RunE: func(cmd *cobra.Command, args []string) error {
			revision, err := catalogue.Load(cmd.Context(), loadOptions)
			if err != nil {
				return catalogueError(err)
			}
			info := catalogueInfoFor(revision)
			if cause := revision.FallbackCause(); cause != nil && options.output == formatText {
				printWarning(cmd.ErrOrStderr(), cause.Error()+". Using the embedded baseline, which may be out of date.")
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
	report := &detailedError{code: codeInternal, summary: err.Error(), cause: err}
	if invalid, ok := errors.AsType[*catalogue.InvalidDefinitionError](err); ok {
		summary := fmt.Sprintf("%s (%s reported)", err, counted(len(invalid.Problems), "problem"))
		report = definitionProblems(summary, invalid.Problems, err)
	}
	if errors.Is(err, catalogue.ErrConnection) {
		report.details = append(report.details, "Check your network and proxy settings")
	}
	if errors.Is(err, catalogue.ErrCertificate) {
		report.details = append(report.details, "If your network requires you to sign in, do so before retrying")
	}
	if errors.Is(err, catalogue.ErrDownload) {
		report.details = append(report.details, "Retry with --offline to use the verified embedded baseline")
	}
	return report
}

type listedComponent struct {
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description"`
}

// catalogueSource is the location shown to users. The reason for using
// the baseline is reported separately by ServerConfigured and Fallback.
type catalogueSource string

const (
	embeddedCatalogue catalogueSource = "embedded"
	remoteCatalogue   catalogueSource = "remote"
)

type catalogueInfo struct {
	Source           catalogueSource `json:"source"`
	CatalogueVersion uint64          `json:"catalogue_version"`
	CatalogueSHA256  string          `json:"catalogue_sha256"`
	ServerConfigured bool            `json:"server_configured"`
	Fallback         bool            `json:"fallback"`
}

func catalogueInfoFor(revision catalogue.Revision) catalogueInfo {
	source := revision.Source()
	digest := revision.DocumentDigest()
	info := catalogueInfo{
		Source:           embeddedCatalogue,
		CatalogueVersion: revision.Version(),
		CatalogueSHA256:  hex.EncodeToString(digest[:]),
		ServerConfigured: source != catalogue.Unconfigured,
		Fallback:         source == catalogue.Fallback,
	}
	if source == catalogue.Remote {
		info.Source = remoteCatalogue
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

func (r catalogueInfo) listText(plural string, components []listedComponent) string {
	var b strings.Builder
	source := "verified download from the catalogue server"
	if r.Source == embeddedCatalogue {
		source = "embedded baseline"
		if !r.ServerConfigured {
			source += ", no catalogue server configured"
		}
	}
	fmt.Fprintf(&b, "Catalogue version %d (%s)\n\n", r.CatalogueVersion, source)
	if len(components) == 0 {
		fmt.Fprintf(&b, "No %s in this catalogue.", plural)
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
