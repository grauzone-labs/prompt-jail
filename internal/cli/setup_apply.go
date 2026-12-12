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
	plan    setupPlan
	repairs []plannedRepair
}

type plannedRepair struct {
	stepIndex int
	apply     func(context.Context) error
	err       error
}

func (r *setupRun) apply(ctx context.Context) error {
	p := &r.plan
	advice := fmt.Sprintf("A fix may be incomplete. Wait for any installer to finish, then run %q before retrying", setupPreviewCommand(p.Backend))
	onInterrupt(ctx, r.interruptFailure, advice)
	for i := range p.Steps {
		if !p.Steps[i].Automatic {
			p.Steps[i].Outcome = fixManual
		}
	}
	var applyErr error
	for i := range r.repairs {
		repair := &r.repairs[i]
		step := &p.Steps[repair.stepIndex]
		if applyErr != nil || ctx.Err() != nil {
			step.Outcome = fixSkipped
			continue
		}
		repair.err = repair.apply(ctx)
		switch {
		case ctx.Err() != nil:
			step.Outcome = fixInterrupted
		case repair.err != nil:
			step.Outcome = fixFailed
			applyErr = fmt.Errorf("the fix for %q failed: %w", step.Check, repair.err)
		default:
			step.Outcome = fixApplied
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return applyErr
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

// interruptBeforeApply reports cancellation during inspection or confirmation.
func interruptBeforeApply(name string) func(error) error {
	return func(cause error) error {
		return fmt.Errorf("%w. No fixes were applied. See what remains with %q", cause, setupPreviewCommand(name))
	}
}

func (r *setupRun) interruptFailure(cause error) error {
	p := &r.plan
	report := interruptedSetupReport{setupPlan: *p, Shared: nil, Checks: nil, restartStatus: p.restarts()}
	diagnostic := fmt.Errorf("%w. See what remains with %q", cause, setupPreviewCommand(p.Backend))
	var details []string
	for _, repair := range r.repairs {
		if err := repair.err; err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, cause) {
			details = append(details, fmt.Sprintf("The fix for %q reported: %s", p.Steps[repair.stepIndex].Check, err))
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
