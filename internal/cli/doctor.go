package cli

import (
	"fmt"

	"github.com/spf13/cobra"
)

const doctorReference = `
Exit codes:
    0  each check determined a status, including missing or outdated
    1  a check reported ERROR or no checks are available for the
       workstation and selected backends
` + usageAndSignalExits + "\n"

func newDoctorCommand(options *globalOptions, registry prerequisiteRegistry) *cobra.Command {
	var name string
	explanation, installation := prerequisiteHelp(registry)
	cmd := readOnly(&cobra.Command{
		Use:   "doctor [options]",
		Short: "Check what you need before using a backend",
		Long: `Check what you need before using a backend to run sandboxes. A backend is
a technology that runs sandboxes, such as Podman on Linux. Prerequisites
include installed programs and system settings the backend needs.

Doctor runs the workstation checks that apply to every backend, plus the
checks available for each backend. Use --backend to select one backend.

Each check reports OK, MISSING or OUTDATED, with a reason and guidance on
what to fix. ERROR means a check could not determine the status. Use
"prompt-jail setup --backend podman --dry-run" to preview fixes for Podman.` + explanation + `

With --output json, an inspection report has "shared" for workstation
checks and "backends", with a "backend" name and "checks" list in each entry.
Each check has a "name", "status", "reason" and "fix". The JSON status is
"ok", "missing", "outdated" or "error". The fix is empty for an OK check.` + backendNamesHelp(registry.backends),
		Example: `  # Check the workstation and all backends
  prompt-jail doctor

  # Check Podman and print the results as JSON
  prompt-jail doctor --backend podman --output json`,
		Args: noArguments,
		RunE: func(cmd *cobra.Command, args []string) error {
			selected := registry.backends
			if cmd.Flags().Changed("backend") {
				registered, err := namedBackend(cmd, registry.backends, name)
				if err != nil {
					return err
				}
				selected = []backendRegistration{registered}
			}
			if !registry.hasChecks(selected...) {
				return &noChecksError{command: cmd.Name(), backend: name}
			}
			report := doctorResult{prerequisiteReport: registry.inspect(cmd.Context(), selected)}
			if err := report.findings().inspectionFailure(); err != nil {
				return &failedReport{error: err, report: report}
			}
			return options.print(cmd.OutOrStdout(), report)
		},
	})
	setHelpReference(cmd, installation+"\n"+doctorReference)
	cmd.Flags().StringVar(&name, "backend", "", "Check this `backend` (default: all)")
	return cmd
}

type doctorResult struct {
	prerequisiteReport
}

var _ reportWithGuidance = doctorResult{}

func (doctorResult) failureGuidance(code errorCode) reportGuidance {
	return checkFailureGuidance(code)
}

func (r doctorResult) text() string {
	text := r.prerequisiteReport.text()
	var hinted bool
	for _, report := range r.Backends {
		if report.Checks.hasAvailableRepair() {
			text += fmt.Sprintf("\n\nPreview available fixes with %q.", setupPreviewCommand(report.Backend))
			hinted = true
		}
	}
	if r.Shared.hasAvailableRepair() && !hinted {
		if len(r.Backends) == 1 {
			text += fmt.Sprintf("\n\nPreview shared fixes with %q.", setupPreviewCommand(r.Backends[0].Backend))
		} else {
			text += `

To preview shared fixes, choose a backend from "prompt-jail backend list"
and run "prompt-jail setup --backend <name> --dry-run" with that name.`
		}
	}
	return text
}
