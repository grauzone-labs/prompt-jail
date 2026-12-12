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

func (p *setupPlan) apply(ctx context.Context) error {
	advice := fmt.Sprintf("A fix may be incomplete. Wait for any installer to finish, then run %q before retrying", setupPreviewCommand(p.Backend))
	onInterrupt(ctx, p.interruptFailure, advice)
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

func (p *setupPlan) interruptFailure(cause error) error {
	report := interruptedSetupReport{setupPlan: *p, Shared: nil, Checks: nil, restartStatus: p.restarts()}
	diagnostic := fmt.Errorf("%w. See what remains with %q", cause, setupPreviewCommand(p.Backend))
	var details []string
	for _, step := range p.Steps {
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
