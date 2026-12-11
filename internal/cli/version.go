package cli

import (
	"github.com/spf13/cobra"

	"github.com/grauzone-labs/prompt-jail/internal/terminal"
	"github.com/grauzone-labs/prompt-jail/internal/version"
)

// versionResult reports the version of this build.
type versionResult struct {
	Version string `json:"version"`
}

// text escapes the version for display. JSON uses the original value.
func (r versionResult) text() string { return "prompt-jail " + terminal.Line(r.Version) }

func printVersion(cmd *cobra.Command, options *globalOptions) error {
	return options.print(cmd.OutOrStdout(), versionResult{Version: version.String()})
}

func newVersionCommand(options *globalOptions) *cobra.Command {
	return readOnly(&cobra.Command{
		Use:   "version [options]",
		Short: "Show the version of prompt-jail",
		Long: `Show the version of this build of prompt-jail.

"prompt-jail --version" shows the same.`,
		Example: `  # Show the version
  prompt-jail version

  # Show it as JSON, for scripts
  prompt-jail version --output json`,
		Args: noArguments,
		RunE: func(cmd *cobra.Command, args []string) error {
			return printVersion(cmd, options)
		},
	})
}
