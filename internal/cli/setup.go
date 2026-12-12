package cli

import (
	"context"
	"fmt"
	"runtime"
	"strings"

	"github.com/spf13/cobra"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
)

const setupReference = `{{- .Annotations.installationHelp }}

Exit codes and interrupts:

A failed fix stops later fixes. Setup rechecks after attempting fixes
unless interrupted. It exits 0 if all checks pass or only a restart remains.
A dry run also exits 0 for missing or outdated prerequisites. Setup exits 1
if no checks exist, a check or fix fails, or a prerequisite remains unmet.
It also exits 1 if it cannot ask for approval, you decline, or the answer
is unreadable, incomplete or too long.

Ctrl-C during initial checks or at the prompt prevents all fixes. During
a fix, Ctrl-C asks it to stop. Setup skips later fixes and reports each
step without rechecking. It discards any unfinished recheck.

Ctrl-C and Windows Ctrl-Break exit 130. SIGTERM exits 143. A second signal
forces exit and may cut off the report. An installer may keep running.
Wait for it to finish, then use --dry-run with the same backend.

JSON fields for scripts:

The report includes "backend" and "plan". If "backend_checks_available"
is false, only shared checks ran. After an interrupt during fixes, "shared"
and "checks" are null. See "Setup output for scripts" in the README for
all fields and restart warnings.
`

type setupCommand struct {
	options       *globalOptions
	registry      prerequisiteRegistry
	preparePrompt promptPreparation
	yes           bool
}

func newSetupCommand(options *globalOptions, registry prerequisiteRegistry, preparePrompt promptPreparation) *cobra.Command {
	var name string
	setup := setupCommand{options: options, registry: registry, preparePrompt: preparePrompt}
	explanation, installation := noChecksHelp(registry)
	cmd := showsDryRun(&cobra.Command{
		Use:   "setup [options]",
		Short: "Preview and apply fixes for a backend's prerequisites",
		Long: `Setup checks backend and workstation prerequisites and offers to fix them.
The plan lists automatic fixes, their sources and manual steps. It also
shows which fixes need administrator rights or a restart.

Preview with --dry-run. To apply fixes, run setup and wait for the question.
Setup discards earlier input. If setup cannot read your answer, it applies
no fixes. If your terminal cannot discard input, setup refuses to ask.
Review the plan with --dry-run before using --yes to apply it without a
prompt. JSON mode requires --dry-run or --yes and never prompts.` + setupDefaultsHelp(registry.backends) + explanation + backendNamesHelp(registry.backends),
		Example: `  # Preview what setting up Podman would change
  prompt-jail setup --backend podman --dry-run

  # Apply the fixes after confirming the plan
  prompt-jail setup

  # Apply fixes from a script and get a JSON result
  prompt-jail setup --yes --output json`,
		Args: noArguments,
		RunE: func(cmd *cobra.Command, args []string) error {
			var selected backendRegistration
			if cmd.Flags().Changed("backend") {
				var err error
				selected, err = namedBackend(cmd, registry.backends, name)
				if err != nil {
					return err
				}
			} else {
				var found bool
				selected, found = defaultSetupBackend(registry.backends, runtime.GOOS)
				if !found {
					return newUsageError(cmd, "setup requires --backend on this operating system. %s", backendNamesHint)
				}
			}
			return setup.run(cmd, selected)
		},
	})
	// Show reference material after the examples and options. Keep backend
	// descriptions and URLs as template data, never template source.
	cmd.Annotations["installationHelp"] = installation
	cmd.SetUsageTemplate(usageTemplate + setupReference)
	cmd.Flags().StringVar(&name, "backend", "", "Use this `backend` (see defaults above)")
	cmd.Flags().BoolVar(&setup.yes, "yes", false, "Apply fixes without asking for confirmation")
	return cmd
}

func setupDefaultsHelp(backends []backendRegistration) string {
	var defaults []string
	for _, registered := range backends {
		if registered.DefaultSetupOn.goos != "" {
			defaults = append(defaults, registered.Name+" on "+registered.DefaultSetupOn.label)
		}
	}
	if len(defaults) == 0 {
		return "\n\nChoose a backend with --backend."
	}
	return "\n\nSetup defaults to " + strings.Join(defaults, " and ") +
		".\nOn other operating systems, choose a backend with --backend."
}

func defaultSetupBackend(backends []backendRegistration, operatingSystem string) (backendRegistration, bool) {
	for _, registered := range backends {
		if registered.DefaultSetupOn.goos == operatingSystem {
			return registered, true
		}
	}
	return backendRegistration{}, false
}

func (setup setupCommand) run(cmd *cobra.Command, selected backendRegistration) error {
	ctx := cmd.Context()
	hasChecks := setup.registry.hasChecks(selected)
	if setup.options.output == formatJSON && !setup.yes && !setup.options.dryRun {
		if !hasChecks {
			return confirmationRequired(fmt.Sprintf("%s for %s and setup cannot ask for confirmation in JSON mode", errNoPrerequisiteChecks, selected.Name),
				"There is no plan to preview with --dry-run or apply with --yes.",
				noChecksHelpHint(cmd.Name(), selected.Name))
		}
		return confirmationRequired("setup needs confirmation. " + previewBeforeApproval)
	}
	if !hasChecks {
		return noChecksError(cmd.Name(), selected.Name)
	}
	state := interruptStateFrom(ctx)
	changes := newSetupRun(selected.Name)
	if !setup.options.dryRun {
		if err := state.trackChanges(changes); err != nil {
			return err
		}
	}
	observed, err := setup.registry.inspectSetup(ctx, selected)
	if err != nil {
		return err
	}
	initial := observed.report().findings()
	changes.preparePlan(observed)
	if setup.options.dryRun {
		if err := initial.inspectionFailure(); err != nil {
			return &failedReport{error: err, report: changes.plan}
		}
		return setup.options.print(cmd.OutOrStdout(), changes.plan)
	}

	if changes.plan.hasAutomaticSteps() {
		if setup.options.output == formatText {
			if err := printReport(cmd.ErrOrStderr(), changes.plan); err != nil {
				return fmt.Errorf("show setup plan: %w", err)
			}
		}
		if !setup.yes {
			if err := confirmSetup(ctx, cmd.InOrStdin(), cmd.ErrOrStderr(), setup.preparePrompt); err != nil {
				return err
			}
		}
		advice := "A fix may be incomplete. Wait for any installer to finish before retrying. " + remainingFixes(selected.Name)
		state.setForcedExitAdvice(advice)
		changes.apply(ctx)
		// A repair may change the workstation before it fails. Inspect it
		// again to show what still needs attention.
		observed, err = setup.registry.inspectSetup(ctx, selected)
		if err != nil {
			return err
		}
	}
	report, err := changes.complete(observed)
	if err != nil {
		return err
	}
	return setup.options.print(cmd.OutOrStdout(), report)
}

type setupPlan struct {
	Backend                string           `json:"backend"`
	Steps                  []setupStep      `json:"plan"`
	BackendChecksAvailable bool             `json:"backend_checks_available"`
	CheckErrors            []planCheckError `json:"check_errors,omitempty"`
}

type planCheckError struct {
	prerequisiteFinding
	Shared bool `json:"shared"`
}

type setupStep struct {
	Check           string     `json:"check"`
	Fix             string     `json:"fix"`
	Shared          bool       `json:"shared"`
	Automatic       bool       `json:"automatic"`
	Source          string     `json:"source,omitempty"`
	RequiresAdmin   bool       `json:"requires_admin"`
	RequiresRestart bool       `json:"requires_restart"`
	Outcome         fixOutcome `json:"outcome,omitempty"`
}

func (r *setupRun) preparePlan(inspection setupInspection) {
	r.plan.BackendChecksAvailable = len(inspection.Checks) > 0
	for _, group := range inspection.groups() {
		r.addFindings(group)
	}
}

func (r *setupRun) addFindings(group scopedFindings) {
	p := &r.plan
	for _, finding := range group.findings {
		switch finding.Status {
		case string(backend.PrerequisiteOK):
			continue
		case statusError:
			p.CheckErrors = append(p.CheckErrors, planCheckError{prerequisiteFinding: finding, Shared: group.shared})
			continue
		}
		step := setupStep{Check: finding.Name, Fix: finding.Fix, Shared: group.shared}
		if repair := finding.repair; repair != nil {
			step.Automatic = true
			step.Source = repair.Source
			step.RequiresAdmin = repair.RequiresAdmin
			step.RequiresRestart = repair.RequiresRestart
			r.repairs = append(r.repairs, plannedRepair{stepIndex: len(p.Steps), apply: repair.Apply})
		}
		p.Steps = append(p.Steps, step)
	}
}

func (p setupPlan) hasAutomaticSteps() bool {
	for _, step := range p.Steps {
		if step.Automatic {
			return true
		}
	}
	return false
}

type setupInspection struct {
	backend string
	Shared  prerequisiteFindings `json:"shared"`
	Checks  prerequisiteFindings `json:"checks"`
}

type scopedFindings struct {
	findings prerequisiteFindings
	shared   bool
}

func (i setupInspection) groups() [2]scopedFindings {
	return [2]scopedFindings{{findings: i.Shared, shared: true}, {findings: i.Checks}}
}

// Do not start a recheck after an interrupt, or use incomplete findings
// from an inspection cancelled in progress.
func (registry prerequisiteRegistry) inspectSetup(ctx context.Context, selected backendRegistration) (setupInspection, error) {
	if cause := context.Cause(ctx); cause != nil {
		return setupInspection{}, cause
	}
	report := registry.inspect(ctx, []backendRegistration{selected})
	return setupInspection{backend: selected.Name, Shared: report.Shared, Checks: report.Backends[0].Checks}, context.Cause(ctx)
}

func (i setupInspection) report() prerequisiteReport {
	return prerequisiteReport{Shared: i.Shared, Backends: []backendReport{{Backend: i.backend, Checks: i.Checks}}}
}

func setupPreviewCommand(name string) string {
	return backendCommand("setup", name) + " --dry-run"
}
