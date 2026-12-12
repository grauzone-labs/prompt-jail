package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/grauzone-labs/prompt-jail/internal/terminal"
)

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

// completeSetup reports the final inspection, even when a repair failed.
func (options *globalOptions) completeSetup(out io.Writer, plan setupPlan, observed setupInspection, applyErr error) error {
	report := setupResult{
		setupPlan: plan, setupInspection: observed,
		restartStatus: plan.restarts(), applyFailed: applyErr != nil,
	}
	if report.RestartRequired {
		report.markPendingRestarts()
	}
	if applyErr != nil {
		applyErr = fmt.Errorf("%w. Resolve the error, then run %q again to retry available fixes", applyErr, backendCommand("setup", plan.Backend))
		return &failedReport{withCode(codeRepairFailed, applyErr), report}
	}
	all := report.setupInspection.report().findings()
	if err := all.setupFailure(); err != nil {
		var next string
		if plan.hasNewRepair(report.setupInspection) {
			preview := setupPreviewCommand(plan.Backend)
			report.previewAfterRestart = report.RestartRequired
			if report.previewAfterRestart {
				next = fmt.Sprintf("Restart your workstation, then preview remaining fixes with %q", preview)
			} else {
				next = fmt.Sprintf("Preview remaining fixes with %q", preview)
			}
		}
		return &failedReport{options.reportGuidance(err, next), report}
	}
	return options.print(out, report)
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
		if sentence := r.outcomeSentence(step); sentence != "" {
			fmt.Fprintf(&b, sentence+"\n", checkLabel(step.Check, step.Shared))
		}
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

// outcomeSentence reconciles the plan with the recheck. Omit a manual
// step if it no longer needs the user's attention.
func (r setupResult) outcomeSentence(step setupStep) string {
	sentence := outcomeDescriptions[step.Outcome].sentence
	if step.Outcome == fixManual {
		if finding := r.findingForStep(step); finding == nil || !finding.unmet() || finding.repair != nil {
			return ""
		}
	}
	if step.Outcome != fixApplied {
		return sentence
	}
	finding := r.findingForStep(step)
	switch {
	case finding == nil || finding.Status == statusError:
		return "Ran fix for %s. The prerequisite's status could not be determined afterwards."
	case !finding.unmet() || finding.RestartPending:
		return sentence
	case step.RequiresRestart:
		return sentence + " The recheck found a different fix."
	default:
		return "Ran fix for %s. The prerequisite is still unmet."
	}
}
