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
		Use:     "agent [command] [options]",
		Short:   "Commands about AI coding agents",
		Long:    "An agent is an AI coding program that runs in a sandbox.",
		Example: "  prompt-jail agent list --available",
	})
	list := newCatalogueListCommand(options, definition.KindAgent, "list --available [options]", "prompt-jail agent list --available")
	var available bool
	list.Flags().BoolVar(&available, "available", false, "List agents available in the catalogue")
	list.Args = func(cmd *cobra.Command, args []string) error {
		if err := noArguments(cmd, args); err != nil {
			return err
		}
		if !available {
			return newUsageError(cmd, "add --available to list agents in the catalogue")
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
	cmd.AddCommand(newCatalogueListCommand(options, definition.KindModule, "list [options]", "prompt-jail module list"))
	return cmd
}

func newCatalogueListCommand(options *globalOptions, kind definition.Kind, usage, example string) *cobra.Command {
	return readOnly(&cobra.Command{
		Use:   usage,
		Short: fmt.Sprintf("List %ss available in the catalogue", kind),
		Long: fmt.Sprintf(`List %ss from the verified catalogue of component definitions.

The result shows the catalogue version and source, then the name, version
and description of each %s. If the catalogue server is unreachable or
this build has no server configured, the command uses the signed copy in
the program (the embedded baseline).
With --output json, the result has "source", "catalogue_version" and "%ss".`, kind, kind, kind),
		Example: "  " + example + "\n  " + example + " --output json",
		Args:    noArguments,
		RunE: func(cmd *cobra.Command, args []string) error {
			revision, err := catalogue.Load(cmd.Context())
			var invalid *catalogue.InvalidDefinition
			if errors.As(err, &invalid) {
				summary := fmt.Sprintf("%s (%s reported):", err, counted(len(invalid.Problems), "problem"))
				return definitionProblems(summary, invalid.Problems)
			}
			if err != nil {
				return err
			}
			return options.print(cmd.OutOrStdout(), newCatalogueListResult(kind, revision))
		},
	})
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
	r := catalogueListResult{source: revision.Source, version: revision.Version, kind: kind}
	for _, item := range revision.List(kind) {
		r.components = append(r.components, listedComponent{item.Name, item.Version, item.Description})
	}
	return r
}

// MarshalJSON names the list after its kind ("agents" or "modules").
// JSON v2 writes an empty slice as [], including for an empty baseline.
func (r catalogueListResult) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Source           catalogue.Source             `json:"source"`
		CatalogueVersion uint64                       `json:"catalogue_version"`
		List             map[string][]listedComponent `json:",embed"`
	}{
		Source:           r.source,
		CatalogueVersion: r.version,
		List:             map[string][]listedComponent{string(r.kind) + "s": r.components},
	})
}

func (r catalogueListResult) text() string {
	var b strings.Builder
	source := "verified remote catalogue"
	if r.source == catalogue.Embedded {
		source = "embedded baseline"
	}
	fmt.Fprintf(&b, "Catalogue version %d (%s)\n\n", r.version, source)
	if len(r.components) == 0 {
		fmt.Fprintf(&b, "No %ss in this catalogue.", r.kind)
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
