package cli

import "context"

type fixOutcome string

const (
	fixPending     fixOutcome = "" // A preview or active fix has no final outcome.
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

// track registers the report before inspection and binds the eventual
// repairs to the same context and interrupt handler. Only call the returned
// function after the user has approved the plan.
func (r *setupRun) track(ctx context.Context) (apply func() error, err error) {
	state := interruptStateFrom(ctx)
	if err := state.trackChanges(r); err != nil {
		return nil, err
	}
	return func() error { return r.apply(ctx, state) }, nil
}

// apply refuses to start unless the interrupt handler will report this
// exact plan. Repair errors stay on the run so setup can recheck and report.
func (r *setupRun) apply(ctx context.Context, state *interruptState) error {
	if !state.reports(r) {
		return internalBug("cannot apply fixes without the setup interrupt report")
	}
	state.setForcedExitAdvice("A fix may be incomplete. Wait for any installer to finish before retrying. " + remainingFixes(r.plan.Backend))
	p := &r.plan
	r.applyStarted = true
	for i := range p.Steps {
		if p.Steps[i].Automatic {
			p.Steps[i].Outcome = fixSkipped
		} else {
			p.Steps[i].Outcome = fixManual
		}
	}
	for _, repair := range r.repairs {
		if ctx.Err() != nil || r.failedRepair.err != nil {
			break
		}
		r.applyRepair(ctx, repair)
	}
	return nil
}

func (r *setupRun) applyRepair(ctx context.Context, repair plannedRepair) {
	step := &r.plan.Steps[repair.stepIndex]
	step.Outcome = fixPending
	// An interrupt takes precedence even if Apply panics while stopping.
	defer func() {
		if ctx.Err() != nil {
			step.Outcome = fixInterrupted
		}
	}()
	if err := repair.apply(ctx); err != nil {
		r.failedRepair = repairFailure{check: step.Check, err: err}
		step.Outcome = fixFailed
		return
	}
	step.Outcome = fixApplied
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
