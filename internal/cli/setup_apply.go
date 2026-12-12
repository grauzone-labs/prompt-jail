package cli

import (
	"context"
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
	plan         setupPlan
	repairs      []plannedRepair
	failedRepair repairFailure
	applyStarted bool
}

type repairFailure struct {
	check string
	err   error
}

type plannedRepair struct {
	stepIndex int
	apply     func(context.Context) error
}

func newSetupRun(name string) *setupRun {
	return &setupRun{plan: setupPlan{Backend: name, Steps: []setupStep{}}}
}

func (r *setupRun) apply(ctx context.Context, state *interruptState) error {
	p := &r.plan
	advice := "A fix may be incomplete. Wait for any installer to finish before retrying. " + remainingFixes(p.Backend)
	state.setForcedExitAdvice(advice)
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
			r.failedRepair = repairFailure{check: step.Check, err: err}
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
