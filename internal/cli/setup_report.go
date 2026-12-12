package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/grauzone-labs/prompt-jail/internal/terminal"
)

// Only a dry run presents the plan as its final inspection. Keep its
// guidance off the plan embedded in an interrupted report.
type setupPreview struct{ setupPlan }

// setupResult pairs the plan and its outcomes with the final inspection.
type setupResult struct {
	setupPlan
	setupInspection
	restartStatus
	applyFailed            bool
	furtherRepairAvailable bool
}

// interruptedSetupReport has no final inspection. Its two nil lists
// encode as null, distinct from an inspection with no findings (ADR 0025).
type interruptedSetupReport struct {
	setupPlan
	Shared prerequisiteFindings `json:"shared"`
	Checks prerequisiteFindings `json:"checks"`
	restartStatus
}

// remainingFixes tells the user how to check the effects of an interrupted run.
func remainingFixes(name string) string {
	return fmt.Sprintf("See what remains with %q.", setupPreviewCommand(name))
}

func (r *setupRun) interruptFailure(cause error) error {
	p := &r.plan
	if !r.applyStarted {
		return fmt.Errorf("%w. No fixes were applied. %s", cause, remainingFixes(p.Backend))
	}
	report := interruptedSetupReport{setupPlan: *p, Shared: nil, Checks: nil, restartStatus: p.restarts()}
	diagnostic := fmt.Errorf("%w. %s", cause, remainingFixes(p.Backend))
	var details []string
	if err := r.failedRepair.err; err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, cause) {
		details = append(details, fmt.Sprintf("The fix for %q reported: %s", r.failedRepair.check, err))
	}
	if report.restartUncertain && !report.RestartRequired {
		details = append(details, "A restart may be needed if a failed or interrupted fix changed the workstation.")
	}
	if len(details) > 0 {
		diagnostic = &detailedError{summary: diagnostic.Error(), cause: cause, details: details}
	}
	return &failedReport{error: diagnostic, report: report}
}

// complete reports the final inspection, even when a repair failed.
func (r *setupRun) complete(observed setupInspection) (setupResult, error) {
	p := r.plan
	report := setupResult{
		setupPlan: p, setupInspection: observed,
		restartStatus: p.restarts(), applyFailed: r.failedRepair.err != nil,
	}
	if report.RestartRequired {
		report.markPendingRestarts()
	}
	if failed := r.failedRepair; failed.err != nil {
		applyErr := fmt.Errorf("the fix for %q failed: %w. Resolve the error, then run %q again to retry available fixes", failed.check, failed.err, backendCommand("setup", p.Backend))
		return setupResult{}, &failedReport{error: withCode(codeRepairFailed, applyErr), report: report}
	}
	all := report.setupInspection.report().findings()
	if err := all.setupFailure(); err != nil {
		report.furtherRepairAvailable = p.hasNewRepair(report.setupInspection)
		return setupResult{}, &failedReport{error: err, report: report}
	}
	return report, nil
}

var (
	_ reportWithGuidance = setupPreview{}
	_ reportWithGuidance = setupResult{}
)

func (setupPreview) failureGuidance(code errorCode) reportGuidance {
	return checkFailureGuidance(code)
}

func (r setupResult) failureGuidance(code errorCode) reportGuidance {
	guidance := checkFailureGuidance(code)
	if code == codePrerequisitesUnmet {
		guidance.textReference = "See the report above for fixes"
	}
	if r.furtherRepairAvailable {
		guidance.nextStep = r.previewAdvice()
	}
	return guidance
}

func (r setupResult) previewAdvice() string {
	preview := setupPreviewCommand(r.Backend)
	if r.RestartRequired {
		return fmt.Sprintf("Restart your workstation, then preview remaining fixes with %q", preview)
	}
	return fmt.Sprintf("Preview remaining fixes with %q", preview)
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
func (step setupStep) outcomeText() string {
	label := checkLabel(step.Check, step.Shared)
	switch step.Outcome {
	case fixApplied:
		return "Applied fix for " + label + "."
	case fixFailed:
		return "Fix failed for " + label + "."
	case fixInterrupted:
		return "Interrupted fix for " + label + ". Check whether it took effect."
	case fixSkipped:
		return "Skipped fix for " + label + "."
	case fixManual:
		return label + " still needs a manual fix."
	}
	return ""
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

const restartBeforeRetry = "Restart your workstation before retrying setup."

// writeOutcomes lists the steps in plan order. A recheck can change
// the wording or omit a manual step that no longer needs attention.
func (p setupPlan) writeOutcomes(b *strings.Builder, describe func(setupStep) string) {
	b.WriteString("Setup results")
	for _, step := range p.Steps {
		if line := describe(step); line != "" {
			b.WriteByte('\n')
			b.WriteString(line)
		}
	}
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
	r.writeOutcomes(&b, r.outcomeSentence)
	b.WriteByte('\n')
	switch {
	case r.RestartRequired && r.applyFailed:
		b.WriteString(restartBeforeRetry + "\n")
	case r.RestartRequired && !r.furtherRepairAvailable:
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
	r.writeOutcomes(&b, setupStep.outcomeText)
	if r.RestartRequired {
		b.WriteString("\n" + restartBeforeRetry)
	}
	return b.String()
}

// outcomeSentence reconciles the plan with the recheck. Omit a manual
// step if it no longer needs the user's attention.
func (r setupResult) outcomeSentence(step setupStep) string {
	sentence := step.outcomeText()
	if step.Outcome == fixManual {
		if finding := r.findingForStep(step); finding == nil || !finding.unmet() || finding.repair != nil {
			return ""
		}
	}
	if step.Outcome != fixApplied {
		return sentence
	}
	finding := r.findingForStep(step)
	reason := "The prerequisite's status could not be determined afterwards."
	if finding != nil && finding.Status != statusError {
		if !finding.unmet() || finding.RestartPending {
			return sentence
		}
		if step.RequiresRestart {
			return sentence + " The recheck found a different fix."
		}
		reason = "The prerequisite is still unmet."
	}
	return "Ran fix for " + checkLabel(step.Check, step.Shared) + ". " + reason
}
