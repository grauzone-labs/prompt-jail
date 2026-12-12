package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
	"github.com/grauzone-labs/prompt-jail/internal/terminal"
)

func newSetupCommand(options *globalOptions, registry prerequisiteRegistry, preparePrompt promptPreparation) *cobra.Command {
	var name string
	var yes bool
	cmd := showsDryRun(&cobra.Command{
		Use:   "setup [options]",
		Short: "Preview and apply fixes for a backend's prerequisites",
		Long: `Preview and apply fixes for a backend and the workstation prerequisites
shared by all backends. The plan lists the fixes, their sources, and whether
they need administrator rights or a restart. It also lists manual steps.` + setupDefaultsHelp(registry.backends) + `

Use --dry-run to print the plan and exit 0 without making changes, even
when a prerequisite is unmet. The dry run exits 1 if a check reports ERROR
or no checks are available.

In text mode, setup shows the plan on stderr before applying fixes. Answer
at the terminal after the question appears, or pass --yes to skip it.
Checks that report ERROR appear under "Checks without a result".

With --output json, setup never prompts. Use --dry-run to review the plan
or --yes to apply it. Choose one even if you expect no fixes. The JSON
report includes the plan.

After attempting fixes, setup checks the prerequisites again. A failed fix
stops the remaining fixes. Setup exits 1 if no checks are available, a check
reports ERROR, a fix fails, a prerequisite still needs a fix, or confirmation
is missing or declined. Setup exits 0 if all checked prerequisites are met
or the only remaining step is a restart after an applied fix.

Ctrl-C asks the running automatic fix to stop. Setup skips later automatic
fixes and reports each step's outcome. Setup exits 130 after Ctrl-C or
Ctrl-Break on Windows and 143 after SIGTERM. A second signal forces
prompt-jail to exit and can cut off the report. An installer started by
a fix may keep running. Wait for it to finish, then check what remains
with "prompt-jail setup --backend <name> --dry-run" for the same backend.

A JSON report includes "backend", "plan" and "backend_checks_available".
The last field is false when only shared checks ran. Each plan step has
"check", "fix", "shared", "automatic", "requires_admin" and
"requires_restart". Automatic steps also give a "source".

Without --dry-run, "shared" and "checks" give the final workstation and
backend results. Each has "name", "reason", "fix" and a "status" of "ok",
"missing", "outdated" or "error". Setup does not check again after an
interrupt, so an interrupted repair report sets both lists to null.
If automatic fixes ran, each step records its "outcome" as "applied",
"manual", "failed", "interrupted" or "skipped". An interrupted automatic
fix may have changed the workstation.

"restart_required" means an applied fix needs the workstation to restart.
A check waiting for that restart has "restart_pending" set to true.
After an interrupt, check "error.details" for repair errors and possible
restart requirements even when "restart_required" is false.
"check_errors" lists initial checks with "status": "error". Each entry has
the same fields as a doctor check and a "shared" flag.` + backendNamesHelp(registry.backends),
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
	onInterrupt(ctx, func(cause error) error {
		return setupInterrupt(fmt.Errorf("%w. No fixes were applied", cause), selected.Name)
	}, "")
	observed, err := registry.inspectSetup(ctx, selected)
	if err != nil {
		return err
	}
	initial := observed.report().findings()
	if len(initial) == 0 {
		return noPrerequisiteChecks(selected.Name)
	}
	plan := newSetupPlan(observed)
	if options.dryRun {
		if err := initial.inspectionFailure(); err != nil {
			return &failedReport{options.reportGuidance(err), plan}
		}
		return options.print(cmd.OutOrStdout(), plan)
	}

	var applyErr error
	if plan.hasAutomaticSteps() {
		if options.output == formatText {
			if err := printReport(cmd.ErrOrStderr(), plan); err != nil {
				return fmt.Errorf("show setup plan: %w", err)
			}
		}
		if !yes {
			if err := confirmSetup(ctx, cmd.InOrStdin(), cmd.ErrOrStderr(), preparePrompt); err != nil {
				return err
			}
		}
		advice := fmt.Sprintf("A fix may be incomplete. Wait for any installer to finish, then run %q before retrying.", setupPreviewCommand(selected.Name))
		onInterrupt(ctx, plan.interruptReport, advice)
		applyErr = plan.apply(ctx)
		// A repair may change the workstation before it fails. Inspect it
		// again to show what still needs attention.
		observed, err = registry.inspectSetup(ctx, selected)
		if err != nil {
			return err
		}
	}
	report := setupResult{
		setupPlan: plan, setupInspection: observed,
		restartStatus: plan.restarts(), applyFailed: applyErr != nil,
	}
	if report.RestartRequired {
		report.markPendingRestarts()
	}
	if applyErr != nil {
		applyErr = fmt.Errorf("%w. Resolve the error, then run %q again to retry available fixes", applyErr, backendCommand("setup", selected.Name))
		return &failedReport{withCode(codeRepairFailed, applyErr), report}
	}
	all := report.setupInspection.report().findings()
	if err := all.setupFailure(); err != nil {
		err = options.reportGuidance(err)
		if plan.hasNewRepair(report.setupInspection) {
			preview := setupPreviewCommand(selected.Name)
			report.previewAfterRestart = report.RestartRequired
			if report.previewAfterRestart {
				err = fmt.Errorf("%w. Restart your workstation, then preview remaining fixes with %q", err, preview)
			} else {
				err = fmt.Errorf("%w. Preview remaining fixes with %q", err, preview)
			}
		}
		return &failedReport{err, report}
	}
	return options.print(cmd.OutOrStdout(), report)
}

type fixOutcome string

const (
	fixManual      fixOutcome = "manual"
	fixApplied     fixOutcome = "applied"
	fixFailed      fixOutcome = "failed"
	fixSkipped     fixOutcome = "skipped"
	fixInterrupted fixOutcome = "interrupted"
)

// Both reports describe each outcome the same way unless a recheck
// gives additional information about the effect of a fix.
var outcomeDescriptions = map[fixOutcome]struct {
	sentence        string
	changeUncertain bool
}{
	fixApplied:     {sentence: "Applied fix for %s."},
	fixFailed:      {sentence: "Fix failed for %s.", changeUncertain: true},
	fixInterrupted: {sentence: "Interrupted fix for %s.", changeUncertain: true},
	fixSkipped:     {sentence: "Skipped fix for %s."},
	fixManual:      {sentence: "%s still needs a manual fix."},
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
	apply           func(context.Context) error
	applyErr        error
}

func newSetupPlan(inspection setupInspection) setupPlan {
	plan := setupPlan{Backend: inspection.backend, Steps: []setupStep{}, BackendChecksAvailable: len(inspection.Checks) > 0}
	for _, group := range inspection.groups() {
		plan.addFindings(group)
	}
	return plan
}

func (p *setupPlan) addFindings(group scopedFindings) {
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
			step.apply = repair.Apply
		}
		p.Steps = append(p.Steps, step)
	}
}

func (p setupPlan) text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Setup plan for %s", terminal.Line(p.Backend))
	if !p.BackendChecksAvailable {
		b.WriteString("\n" + noBackendChecks)
	}
	if len(p.Steps) == 0 && len(p.CheckErrors) == 0 {
		b.WriteString("\n" + p.satisfiedText())
	}
	if len(p.CheckErrors) > 0 {
		b.WriteString("\n\nChecks without a result")
		for _, failed := range p.CheckErrors {
			fmt.Fprintf(&b, "\n%s: %s", checkLabel(failed.Name, failed.Shared), terminal.Line(failed.Reason))
		}
	}
	if len(p.Steps) > 0 {
		b.WriteString("\n\nFixes")
	}
	for _, step := range p.Steps {
		label := checkLabel(step.Check, step.Shared)
		if !step.Automatic {
			fmt.Fprintf(&b, "\n%s: manual step\n  Fix: %s", label, terminal.Line(step.Fix))
			continue
		}
		fmt.Fprintf(&b, "\n%s: setup can apply this fix\n  Fix: %s\n  Source: %s\n  Administrator rights required: %s\n  Restart required: %s",
			label, terminal.Line(step.Fix), terminal.Line(step.Source), yesOrNo(step.RequiresAdmin), yesOrNo(step.RequiresRestart))
	}
	return b.String()
}

func (p setupPlan) satisfiedText() string {
	if p.BackendChecksAvailable {
		return "All prerequisites are met."
	}
	return "Shared workstation prerequisites are met."
}

func checkLabel(name string, shared bool) string {
	label := terminal.Line(name)
	if shared {
		label += " (shared workstation check)"
	}
	return label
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

func (p *setupPlan) apply(ctx context.Context) error {
	var applyErr error
	for i := range p.Steps {
		step := &p.Steps[i]
		switch {
		case !step.Automatic:
			step.Outcome = fixManual
		case applyErr != nil:
			step.Outcome = fixSkipped
		case ctx.Err() != nil:
			step.Outcome = fixSkipped
			applyErr = ctx.Err()
		default:
			err := step.apply(ctx)
			step.applyErr = err
			if ctx.Err() != nil {
				step.Outcome = fixInterrupted
				applyErr = ctx.Err()
				continue
			}
			if err != nil {
				step.Outcome = fixFailed
				applyErr = fmt.Errorf("the fix for %q failed: %w", step.Check, err)
				continue
			}
			step.Outcome = fixApplied
		}
	}
	return applyErr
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

type setupResult struct {
	setupPlan
	setupInspection
	restartStatus
	applyFailed         bool
	previewAfterRestart bool
}

// interruptedSetupReport has no final inspection. Its two nil lists
// encode as null, distinct from an inspection with no findings (ADR 0025).
type interruptedSetupReport struct {
	setupPlan
	Shared prerequisiteFindings `json:"shared"`
	Checks prerequisiteFindings `json:"checks"`
	restartStatus
}

// restartStatus depends on what the repairs did, even without a recheck.
type restartStatus struct {
	RestartRequired  bool `json:"restart_required"`
	restartUncertain bool
}

func (p setupPlan) restarts() restartStatus {
	var status restartStatus
	for _, step := range p.Steps {
		if !step.RequiresRestart {
			continue
		}
		if outcomeDescriptions[step.Outcome].changeUncertain {
			status.restartUncertain = true
		}
		if step.Outcome == fixApplied {
			status.RestartRequired = true
		}
	}
	return status
}

// Only a matching unmet prerequisite can be waiting for a restart.
func (r *setupResult) markPendingRestarts() {
	for _, step := range r.Steps {
		if !step.RequiresRestart || step.Outcome != fixApplied {
			continue
		}
		if finding := r.findingForStep(step); finding != nil && finding.unmet() && step.matchesFix(*finding) {
			finding.RestartPending = true
		}
	}
}

func (r *setupResult) findingForStep(step setupStep) *prerequisiteFinding {
	findings := r.Checks
	if step.Shared {
		findings = r.Shared
	}
	for i := range findings {
		if findings[i].Name == step.Check {
			return &findings[i]
		}
	}
	return nil
}

func (findings prerequisiteFindings) setupFailure() error {
	if err := findings.inspectionFailure(); err != nil {
		return err
	}
	for _, finding := range findings {
		if finding.unmet() && !finding.RestartPending {
			return errPrerequisitesUnmet
		}
	}
	return nil
}

func (r setupResult) text() string {
	report := r.setupInspection.report()
	if !r.hasAutomaticSteps() {
		status := "No automatic fixes to apply."
		if report.findings().setupFailure() == nil {
			status = r.satisfiedText()
		}
		return status + "\n\n" + report.text()
	}
	var b strings.Builder
	b.WriteString("Setup results\n")
	for _, step := range r.Steps {
		label := checkLabel(step.Check, step.Shared)
		sentence := outcomeDescriptions[step.Outcome].sentence
		switch step.Outcome {
		case fixApplied:
			finding := r.findingForStep(step)
			switch {
			case finding == nil || finding.Status == statusError:
				sentence = "Ran fix for %s. The prerequisite's status could not be determined afterwards."
			case finding.unmet() && !finding.RestartPending && step.RequiresRestart:
				sentence += " The recheck found a different fix."
			case finding.unmet() && !finding.RestartPending:
				sentence = "Ran fix for %s. The prerequisite is still unmet."
			}
		case fixManual:
			if finding := r.findingForStep(step); finding == nil || !finding.unmet() || finding.repair != nil {
				continue
			}
		}
		fmt.Fprintf(&b, sentence+"\n", label)
	}
	switch {
	case r.RestartRequired && r.applyFailed:
		b.WriteString("Restart your workstation before retrying setup.\n")
	case r.RestartRequired && !r.previewAfterRestart:
		fmt.Fprintf(&b, "Restart your workstation, then run %q to check the result.\n", backendCommand("doctor", r.Backend))
	case r.restartUncertain:
		b.WriteString("If the failed fix changed the workstation, restart before retrying setup.\n")
	}
	b.WriteByte('\n')
	b.WriteString(report.text())
	return b.String()
}

// Interrupted reports describe only the approved plan and its outcomes.
// There is no final inspection from which to infer the workstation's state.
func (r interruptedSetupReport) text() string {
	var b strings.Builder
	b.WriteString("Setup results")
	for _, step := range r.Steps {
		label := checkLabel(step.Check, step.Shared)
		b.WriteByte('\n')
		fmt.Fprintf(&b, outcomeDescriptions[step.Outcome].sentence, label)
		if step.Outcome == fixInterrupted {
			b.WriteString(" Check whether it took effect.")
		}
	}
	if r.RestartRequired {
		b.WriteString("\nRestart your workstation before retrying setup.")
	}
	return b.String()
}

func backendCommand(command, name string) string {
	return "prompt-jail " + command + " --backend " + name
}

func setupPreviewCommand(name string) string {
	return backendCommand("setup", name) + " --dry-run"
}

type promptPreparation func(io.Reader, io.Writer) error

// prepareSetupPrompt fails closed unless both streams are terminals and
// queued answers can be discarded. Call just before writing the question.
func prepareSetupPrompt(in io.Reader, out io.Writer) error {
	return prepareTerminal(in, out, discardInput)
}

// prepareTerminal checks both streams before discarding any queued input.
func prepareTerminal(in io.Reader, out io.Writer, discard func(uintptr) error) error {
	stdin, inputIsFile := in.(interface{ Fd() uintptr })
	stderr, outputIsFile := out.(interface{ Fd() uintptr })
	if !inputIsFile || !outputIsFile || !term.IsTerminal(int(stdin.Fd())) || !term.IsTerminal(int(stderr.Fd())) {
		// Keep the existing text diagnostic for piped input.
		return confirmationRequired("setup needs terminal confirmation. Use --yes to apply the plan or --dry-run to preview it")
	}
	if discard(stdin.Fd()) != nil {
		return confirmationRequired("setup cannot clear pending terminal input. " + previewBeforeApproval)
	}
	return nil
}

const previewBeforeApproval = "Review the plan with --dry-run, then apply it with --yes"

func confirmationRequired(message string) error {
	return withCode(codeConfirmationRequired, errors.New(message))
}

func (plan *setupPlan) interruptReport(cause error) error {
	report := interruptedSetupReport{setupPlan: *plan, Shared: nil, Checks: nil, restartStatus: plan.restarts()}
	diagnostic := setupInterrupt(cause, plan.Backend)
	var details []string
	for _, step := range plan.Steps {
		if err := step.applyErr; err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, cause) {
			details = append(details, fmt.Sprintf("The fix for %q reported: %s", step.Check, err))
		}
	}
	if report.restartUncertain && !report.RestartRequired {
		details = append(details, "A restart may be needed if a failed or interrupted fix changed the workstation.")
	}
	if len(details) > 0 {
		diagnostic = &detailedError{summary: diagnostic.Error(), cause: cause, details: details}
	}
	return &failedReport{diagnostic, report}
}

// setupInterrupt names the command that can safely check what remains.
func setupInterrupt(cause error, name string) error {
	return fmt.Errorf("%w. See what remains with %q", cause, setupPreviewCommand(name))
}

func confirmSetup(ctx context.Context, in io.Reader, out io.Writer, preparePrompt promptPreparation) error {
	if err := preparePrompt(in, out); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(out, "Apply the fixes prompt-jail can make? [y/N]"); err != nil {
		return fmt.Errorf("ask for setup confirmation: %w", err)
	}
	line, err := interruptibleRead(ctx, func() ([]byte, error) { return bufio.NewReader(in).ReadSlice('\n') })
	return confirmationAnswer(line, err)
}

// confirmationAnswer treats a missing or incomplete answer as refusal.
func confirmationAnswer(line []byte, err error) error {
	if errors.Is(err, bufio.ErrBufferFull) {
		return withCode(codeCancelled, errors.New("setup confirmation is too long. No fixes were applied"))
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return withCode(codeCancelled, fmt.Errorf("read setup confirmation: %w", err))
	}
	if err == nil {
		switch strings.ToLower(strings.TrimSpace(string(line))) {
		case "y", "yes":
			return nil
		}
	}
	return withCode(codeCancelled, errors.New("setup cancelled. No fixes were applied"))
}
