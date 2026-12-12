package cli

import (
	"context"
	"fmt"
	"runtime"
	"strings"

	"github.com/spf13/cobra"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
)

const setupReference = `Confirmation, failures and interrupts:
  Setup discards input typed before the question. If your terminal
  cannot discard pending input, setup refuses to ask.
  ` + previewBeforeApproval + ` if you agree.
  If setup cannot read your answer, it applies no fixes.

  If an automatic fix fails, setup skips later automatic fixes and rechecks
  the workstation.

  Ctrl-C asks any running fix to stop. Setup skips later automatic fixes
  and reports each step without rechecking. It discards partial results
  if you interrupt a recheck.

  A second signal forces exit and may cut off the report.
  ` + firstSignalExit + `

  An interrupted fix may have started an installer. Wait for it to finish,
  then run setup with --dry-run for the same backend.

Exit codes:
    0  setup succeeded
       - all prerequisites are met or only a restart remains
       - a dry run completed without check errors
    1  setup failed or could not proceed
       - a check or fix failed, or a prerequisite is still unmet
       - no checks are available
       - the plan was declined or the answer was unusable
       - JSON mode was used without --dry-run or --yes
       - setup cannot ask because stdin or stderr is not a terminal
         or because the terminal cannot discard pending input
` + usageAndSignalExits + `

JSON fields for scripts:
  A preview includes "backend", "plan" and "backend_checks_available".
  If "backend_checks_available" is false, only shared workstation checks
  ran. Initial check errors appear in "check_errors" when present.

  The final report also includes "shared", "checks" and "restart_required".
  When automatic fixes run, each plan step records its "outcome".
  An interrupt during fixes or rechecking leaves "shared" and "checks"
  null. Read "error.details" for repair errors and restart warnings.`

type setupCommand struct {
	options       *globalOptions
	registry      prerequisiteRegistry
	preparePrompt promptPreparation
	yes           bool
}

func newSetupCommand(options *globalOptions, registry prerequisiteRegistry, preparePrompt promptPreparation) *cobra.Command {
	var name string
	guidance, notice := registry.checkGuidance()
	setup := setupCommand{options: options, registry: registry, preparePrompt: preparePrompt}
	cmd := showsDryRun(&cobra.Command{
		Use:   "setup [options]",
		Short: "Preview and apply fixes for a backend's prerequisites",
		Long: `Setup checks backend and workstation prerequisites and offers to fix them.
The plan lists automatic fixes, their sources and manual steps. It also
shows which fixes need administrator rights or a restart.

Preview the plan with --dry-run. Once you have reviewed it, run setup and
answer the question or use --yes to apply fixes without a prompt.
JSON mode never prompts and requires --dry-run or --yes.` + setupDefaultsHelp(registry.backends) + guidance + backendNamesHelp(registry.backends),
		Example: notice + `  # Preview what setting up Podman would change
  prompt-jail setup --backend podman --dry-run

  # Review the plan and answer y at [y/N] to apply the fixes
  prompt-jail setup --backend podman

  # Preview and then apply fixes from a script
  prompt-jail setup --backend podman --dry-run --output json
  prompt-jail setup --backend podman --yes --output json`,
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
	setHelpReference(cmd, setupReference)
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

// checkRequest enforces JSON approval first, even if no checks apply.
// Neither decision runs a check or constructs a plan.
func (setup setupCommand) checkRequest(selected backendRegistration) error {
	available := setup.registry.hasApplicableChecks(selected)
	if !setup.options.dryRun && setup.needsJSONApproval() {
		if !available {
			return noPlanToApprove(selected.Name)
		}
		return missingSetupApproval()
	}
	if !available {
		return newNoChecksError(selected.Name)
	}
	return nil
}

// needsJSONApproval is checked before inspection and again before applying.
func (setup setupCommand) needsJSONApproval() bool {
	return setup.options.output == formatJSON && !setup.yes
}

func missingSetupApproval() error {
	return confirmationRequired("setup needs confirmation. " + previewBeforeApproval)
}

// approve shows the plan before asking. JSON mode cannot prompt, even
// if called independently of the pre-inspection check.
func (setup setupCommand) approve(cmd *cobra.Command, plan setupPlan) error {
	if setup.needsJSONApproval() {
		return missingSetupApproval()
	}
	if setup.options.output == formatJSON {
		return nil
	}
	if err := printReport(cmd.ErrOrStderr(), plan); err != nil {
		return fmt.Errorf("show setup plan: %w", err)
	}
	if setup.yes {
		return nil
	}
	return confirmSetup(cmd.Context(), cmd.InOrStdin(), cmd.ErrOrStderr(), setup.preparePrompt)
}

func (setup setupCommand) run(cmd *cobra.Command, selected backendRegistration) error {
	ctx := cmd.Context()
	if err := setup.checkRequest(selected); err != nil {
		return err
	}
	changes := newSetupRun(selected.Name)
	var apply func() error
	if !setup.options.dryRun {
		var err error
		apply, err = changes.track(ctx)
		if err != nil {
			return err
		}
	}
	observed, err := setup.registry.inspectSetup(ctx, selected)
	if err != nil {
		return err
	}
	changes.preparePlan(observed)
	if setup.options.dryRun {
		preview := setupPreview{changes.plan}
		if err := observed.report().findings().inspectionFailure(); err != nil {
			return &failedReport{error: err, report: preview}
		}
		return setup.options.print(cmd.OutOrStdout(), preview)
	}

	if changes.plan.hasAutomaticSteps() {
		if err := setup.approve(cmd, changes.plan); err != nil {
			return err
		}
		if err := apply(); err != nil {
			return err
		}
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
