package cli

import (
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

The result shows the catalogue version and its source. When the publisher
is unreachable or this build has no publisher configured, the source is the
embedded baseline. Both formats show the name, version and description of
each listed %s.`, kind, kind),
		Example: "  " + example + "\n  " + example + " --output json",
		Args:    noArguments,
		RunE: func(cmd *cobra.Command, args []string) error {
			snapshot, err := catalogue.Load(cmd.Context())
			if err != nil {
				return err
			}
			return options.print(cmd.OutOrStdout(), newCatalogueListResult(kind, snapshot))
		},
	})
}

type listedComponent struct {
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description"`
}

type catalogueListResult struct {
	Source           string             `json:"source"`
	CatalogueVersion uint64             `json:"catalogue_version"`
	Agents           *[]listedComponent `json:"agents,omitempty"`
	Modules          *[]listedComponent `json:"modules,omitempty"`
	kind             definition.Kind
	components       []listedComponent
}

func newCatalogueListResult(kind definition.Kind, snapshot catalogue.Snapshot) catalogueListResult {
	components := []listedComponent{}
	for _, entry := range snapshot.Definitions {
		def := entry.Definition
		if def.Kind == kind {
			components = append(components, listedComponent{def.Name, def.Version, def.Description})
		}
	}
	r := catalogueListResult{Source: snapshot.Source, CatalogueVersion: snapshot.Version, kind: kind, components: components}
	if kind == definition.KindAgent {
		r.Agents = &components
	} else {
		r.Modules = &components
	}
	return r
}

func (r catalogueListResult) text() string {
	var b strings.Builder
	source := "verified remote catalogue"
	if r.Source == "embedded" {
		source = "embedded baseline"
	}
	fmt.Fprintf(&b, "Catalogue version %d (%s)\n\n", r.CatalogueVersion, source)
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
