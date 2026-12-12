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
the program (the embedded baseline). The initial baseline is empty.
With --output json, the result has "source", "catalogue_version" and "%ss".`, kind, kind, kind),
		Example: "  " + example + "\n  " + example + " --output json",
		Args:    noArguments,
		RunE: func(cmd *cobra.Command, args []string) error {
			snapshot, err := catalogue.Load(cmd.Context())
			var invalid *catalogue.InvalidDefinition
			if errors.As(err, &invalid) {
				summary := fmt.Sprintf("%s (%s reported):", err, counted(len(invalid.Problems), "problem"))
				return definitionProblems(summary, invalid.Problems)
			}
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

// A nil slice omits the other kind. A non-nil empty slice prints as [].
type catalogueListResult struct {
	Source           catalogue.Source  `json:"source"`
	CatalogueVersion uint64            `json:"catalogue_version"`
	Agents           []listedComponent `json:"agents,omitzero"`
	Modules          []listedComponent `json:"modules,omitzero"`
}

func newCatalogueListResult(kind definition.Kind, snapshot catalogue.Snapshot) catalogueListResult {
	components := []listedComponent{}
	for _, item := range snapshot.List(kind) {
		components = append(components, listedComponent{item.Name, item.Version, item.Description})
	}
	r := catalogueListResult{Source: snapshot.Source, CatalogueVersion: snapshot.Version}
	if kind == definition.KindAgent {
		r.Agents = components
	} else {
		r.Modules = components
	}
	return r
}

func (r catalogueListResult) text() string {
	var b strings.Builder
	source := "verified remote catalogue"
	if r.Source == catalogue.Embedded {
		source = "embedded baseline"
	}
	fmt.Fprintf(&b, "Catalogue version %d (%s)\n\n", r.CatalogueVersion, source)
	kind, components := definition.KindAgent, r.Agents
	if components == nil {
		kind, components = definition.KindModule, r.Modules
	}
	if len(components) == 0 {
		fmt.Fprintf(&b, "No %ss in this catalogue.", kind)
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
