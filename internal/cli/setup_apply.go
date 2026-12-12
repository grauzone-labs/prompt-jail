package cli

import (
	"context"
	"errors"
	"fmt"
)

type fixOutcome string

const (
	fixManual      fixOutcome = "manual"
	fixApplied     fixOutcome = "applied"
	fixFailed      fixOutcome = "failed"
	fixSkipped     fixOutcome = "skipped"
	fixInterrupted fixOutcome = "interrupted"
)

// changeUncertain reports whether a repair may have partially succeeded.
func (outcome fixOutcome) changeUncertain() bool {
	return outcome == fixFailed || outcome == fixInterrupted
}

// setupRun keeps executable repairs and their errors out of the report.
// Steps are appended in plan order and never reordered after approval.
type setupRun struct {
	plan             setupPlan
	repairs          []plannedRepair
	repairDiagnostic error
	applyStarted     bool
}

type plannedRepair struct {
	stepIndex int
	apply     func(context.Context) error
}

func newSetupRun(ctx context.Context, name string) *setupRun {
	run := &setupRun{plan: setupPlan{Backend: name, Steps: []setupStep{}}}
	trackChanges(ctx, run)
	return run
}

func (r *setupRun) apply(ctx context.Context) error {
	p := &r.plan
	advice := "A fix may be incomplete. Wait for any installer to finish before retrying. " + remainingFixes(p.Backend)
	setForcedExitAdvice(ctx, advice)
	r.applyStarted = true
	for i := range p.Steps {
		if p.Steps[i].Automatic {
			p.Steps[i].Outcome = fixSkipped
		} else {
			p.Steps[i].Outcome = fixManual
		}
	}
	for _, repair := range r.repairs {
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}
		step := &p.Steps[repair.stepIndex]
		// If cancellation unwinds Apply through a panic, the report still
		// identifies the running repair and every step that never started.
		step.Outcome = fixInterrupted
		err := repair.apply(ctx)
		if err != nil {
			r.repairDiagnostic = fmt.Errorf("the fix for %q reported: %w", step.Check, err)
		}
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}
		if err != nil {
			step.Outcome = fixFailed
			return fmt.Errorf("the fix for %q failed: %w", step.Check, err)
		}
		step.Outcome = fixApplied
	}
	return nil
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
		if step.Outcome.changeUncertain() {
			status.restartUncertain = true
		}
		if step.Outcome == fixApplied {
			status.RestartRequired = true
		}
	}
	return status
}

func remainingFixes(name string) string {
	return fmt.Sprintf("See what remains with %q", setupPreviewCommand(name))
}

func (r *setupRun) interruptFailure(cause error) error {
	p := &r.plan
	if !r.applyStarted {
		return fmt.Errorf("%w. No fixes were applied. %s", cause, remainingFixes(p.Backend))
	}
	report := interruptedSetupReport{setupPlan: *p, Shared: nil, Checks: nil, restartStatus: p.restarts()}
	diagnostic := fmt.Errorf("%w. %s", cause, remainingFixes(p.Backend))
	var details []string
	if err := r.repairDiagnostic; err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, cause) {
		details = append(details, err.Error())
	}
	if report.restartUncertain && !report.RestartRequired {
		details = append(details, "A restart may be needed if a failed or interrupted fix changed the workstation.")
	}
	if len(details) > 0 {
		diagnostic = &detailedError{summary: diagnostic.Error(), cause: cause, details: details}
	}
	return &failedReport{diagnostic, report}
}
