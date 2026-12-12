package cli

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
)

const setupJSONReference = `
JSON fields for scripts:

A JSON report includes "backend", "plan" and "backend_checks_available".
The last field is false when only shared checks ran. Each plan step has
"check", "fix", "shared", "automatic", "requires_admin" and
"requires_restart". Automatic steps also give a "source".

Without --dry-run, "shared" and "checks" give the final workstation and
backend results. Each has "name", "reason", "fix" and a "status" of "ok",
"missing", "outdated" or "error". During the initial checks, an interrupt
returns only "error". Once setup starts applying fixes, an interrupt
sets both lists to null because there is no final inspection.
If automatic fixes ran, each step records its "outcome" as "applied",
"manual", "failed", "interrupted" or "skipped". An interrupted automatic
fix may have changed the workstation.

"restart_required" means an applied fix needs the workstation to restart.
A check waiting for that restart has "restart_pending" set to true.
After an interrupt, check "error.details" for errors from automatic fixes
and possible restart requirements even when "restart_required" is false.
"check_errors" lists initial checks with "status": "error". Each entry has
the same fields as a doctor check and a "shared" flag.
`

func newSetupCommand(options *globalOptions, registry prerequisiteRegistry, preparePrompt promptPreparation) *cobra.Command {
	var name string
	var yes bool
	cmd := showsDryRun(&cobra.Command{
		Use:   "setup [options]",
		Short: "Preview and apply fixes for a backend's prerequisites",
		Long: `Preview and apply fixes for a backend and the workstation prerequisites
shared by all backends. The plan lists the fixes, their sources, and whether
they need administrator rights or a restart. It also lists manual steps.` + setupDefaultsHelp(registry.backends) + registry.noChecksHelp() + `

Use --dry-run to print the plan and exit 0 without making changes, even
when a prerequisite is unmet. The dry run exits 1 if a check reports ERROR
or no checks are available.

In text mode, setup shows the plan on stderr before applying fixes.
Wait for the question before answering. Setup discards earlier input.
If setup cannot read your answer, it applies no fixes.
Pass --yes to skip the question.

With --output json, setup never prompts. Use --dry-run to review the plan
or --yes to apply it. Choose one even if you expect no fixes. The JSON
report includes the plan.

Unless interrupted, setup rechecks prerequisites after attempting fixes.
A failed fix stops later fixes. Setup exits 1 if no checks are available,
a check reports ERROR, a fix fails, a prerequisite still needs a fix, or
confirmation is missing or declined. Setup exits 0 if all checks pass or
the only remaining step is a restart after an applied fix.
In text mode, checks that report ERROR appear under "Checks without a result".

Ctrl-C during the initial checks or confirmation stops setup before it
applies any fixes. Once setup starts applying fixes, Ctrl-C asks the
running automatic fix to stop. Setup skips later automatic fixes and
reports each step's outcome without checking again. If a recheck is
already running, setup discards its partial results.

Setup exits 130 after Ctrl-C and 143 after SIGTERM. On Windows, Ctrl-Break
also gives 130. A second signal forces prompt-jail to exit and can cut off
the report. An installer may keep running. Wait for it to finish,
then run "prompt-jail setup --backend <name> --dry-run" to see what
remains. Replace <name> with the backend you were setting up.` + backendNamesHelp(registry.backends),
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
			return registry.runSetup(cmd, options, selected, yes, preparePrompt)
		},
	})
	// Keep examples and options together before the field reference for scripts.
	cmd.SetUsageTemplate(usageTemplate + setupJSONReference)
	cmd.Flags().StringVar(&name, "backend", "", "Use this `backend` (see defaults above)")
	cmd.Flags().BoolVar(&yes, "yes", false, "Apply fixes without asking for confirmation")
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
	return "\n\nSetup selects a default backend on these operating systems.\n  " + strings.Join(defaults, "\n  ") +
		"\nOn other operating systems, choose a backend with --backend."
}

func defaultSetupBackend(backends []backendRegistration, operatingSystem string) (backendRegistration, bool) {
	for _, registered := range backends {
		if registered.DefaultSetupOn.goos == operatingSystem {
			return registered, true
		}
	}
	return backendRegistration{}, false
}

func (registry prerequisiteRegistry) runSetup(cmd *cobra.Command, options *globalOptions, selected backendRegistration, yes bool, preparePrompt promptPreparation) error {
	ctx := cmd.Context()
	if options.output == formatJSON && !yes && !options.dryRun {
		return confirmationRequired("setup needs confirmation. " + previewBeforeApproval)
	}
	onInterrupt(ctx, interruptBeforeApply(selected.Name), "")
	observed, err := registry.inspectSetup(ctx, selected)
	if err != nil {
		return err
	}
	initial := observed.report().findings()
	if len(initial) == 0 {
		return noPrerequisiteChecks(selected.Name)
	}
	run := newSetupRun(observed)
	if options.dryRun {
		if err := initial.inspectionFailure(); err != nil {
			return &failedReport{reportGuidance(options.output, err, ""), run.plan}
		}
		return options.print(cmd.OutOrStdout(), run.plan)
	}

	var applyErr error
	if run.plan.hasAutomaticSteps() {
		if options.output == formatText {
			if err := printReport(cmd.ErrOrStderr(), run.plan); err != nil {
				return fmt.Errorf("show setup plan: %w", err)
			}
		}
		if !yes {
			if err := confirmSetup(ctx, cmd.InOrStdin(), cmd.ErrOrStderr(), preparePrompt); err != nil {
				return err
			}
		}
		applyErr = run.apply(ctx)
		// A repair may change the workstation before it fails. Inspect it
		// again to show what still needs attention.
		observed, err = registry.inspectSetup(ctx, selected)
		if err != nil {
			return err
		}
	}
	report, err := run.plan.complete(observed, applyErr, options.output)
	if err != nil {
		return &failedReport{err, report}
	}
	return options.print(cmd.OutOrStdout(), report)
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

func newSetupRun(inspection setupInspection) *setupRun {
	run := &setupRun{plan: setupPlan{
		Backend: inspection.backend, Steps: []setupStep{}, BackendChecksAvailable: len(inspection.Checks) > 0,
	}}
	for _, group := range inspection.groups() {
		run.addFindings(group)
	}
	return run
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

func (p setupPlan) hasNewRepair(inspection setupInspection) bool {
	for _, group := range inspection.groups() {
		for _, finding := range group.findings {
			if !finding.availableRepair() {
				continue
			}
			alreadyApplied := slices.ContainsFunc(p.Steps, func(step setupStep) bool {
				return step.Outcome == fixApplied && step.Shared == group.shared && step.matchesFix(finding)
			})
			if !alreadyApplied {
				return true
			}
		}
	}
	return false
}

func (step setupStep) matchesFix(finding prerequisiteFinding) bool {
	return step.Check == finding.Name && step.Fix == finding.Fix &&
		(finding.repair == nil || step.Source == finding.repair.Source)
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

func backendCommand(command, name string) string {
	return "prompt-jail " + command + " --backend " + name
}

func setupPreviewCommand(name string) string {
	return backendCommand("setup", name) + " --dry-run"
}
