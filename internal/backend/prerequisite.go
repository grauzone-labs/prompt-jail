package backend

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// PrerequisiteStatus describes whether a backend's prerequisite is met.
type PrerequisiteStatus string

const (
	// PrerequisiteOK means the prerequisite is ready to use.
	PrerequisiteOK PrerequisiteStatus = "ok"
	// PrerequisiteMissing means a required program or setting is absent.
	PrerequisiteMissing PrerequisiteStatus = "missing"
	// PrerequisiteOutdated means a present prerequisite needs updating.
	PrerequisiteOutdated PrerequisiteStatus = "outdated"
)

// PrerequisiteCheck is a named, read-only inspection supplied by an adapter.
type PrerequisiteCheck struct {
	// Name is the label shown to the user. It must be nonempty and unique
	// within its group of shared or backend checks. Text output places it
	// on a single line and escapes line breaks.
	Name string
	// Run inspects a requirement for using a backend. Return PrerequisiteOK
	// when it is met, PrerequisiteMissing when it is absent, or
	// PrerequisiteOutdated when it needs updating. After an applied fix that
	// needs a restart, report the status you observe and any fix still
	// needed. RequiresRestart on [PrerequisiteRepair] describes when setup
	// marks the result as waiting for a restart. Return an error if the status
	// cannot be determined. Give external commands and requests a timeout
	// and honor cancellation.
	Run func(context.Context) (PrerequisiteResult, error)
}

// PrerequisiteResult explains the observed status and any necessary fix.
// Reasons, fix descriptions and repair sources appear on single lines in
// text output. The CLI escapes line breaks in those values.
type PrerequisiteResult struct {
	Status PrerequisiteStatus
	// Reason explains the status and must be nonempty.
	Reason string
	// Fix describes the change Apply makes, or the manual step the user can
	// take. It is required for missing and outdated results.
	Fix string
	// Repair is optional. Leave Fix and Repair empty when the result is OK.
	Repair *PrerequisiteRepair
}

// Validate checks that the result has the details needed for a report and,
// when a repair is supplied, for a setup plan.
func (r PrerequisiteResult) Validate() error {
	if strings.TrimSpace(r.Reason) == "" {
		return errors.New("check returned no reason")
	}
	switch r.Status {
	case PrerequisiteOK:
		if r.Fix != "" || r.Repair != nil {
			return errors.New("an OK check must leave fix and repair empty")
		}
	case PrerequisiteMissing, PrerequisiteOutdated:
		if strings.TrimSpace(r.Fix) == "" {
			return errors.New("check returned no fix guidance")
		}
	default:
		return fmt.Errorf("check returned unknown status %q", r.Status)
	}
	if r.Repair != nil && (r.Repair.Apply == nil || strings.TrimSpace(r.Repair.Source) == "") {
		return errors.New("check returned an incomplete repair")
	}
	return nil
}

// PrerequisiteRepair is a change setup can make after showing Fix and these
// details. Apply must limit its changes to the fix described by Fix and
// Source, request any necessary elevated rights itself, and leave the
// prerequisite safe to check and retry if the change fails or the
// workstation state has changed since the check.
// When a restart is needed, Apply leaves it to the user.
//
// On cancellation, Apply must stop or finish promptly at a safe point and
// leave the prerequisite safe to check and retry. A child process may receive
// Ctrl-C directly from the terminal. Give it a chance to stop safely and wait
// for it before returning. For changes that cannot safely be killed mid-step,
// replace exec.CommandContext's default Kill with a graceful Cancel and
// choose a WaitDelay that allows cleanup.
type PrerequisiteRepair struct {
	// Source names where an installation or update comes from, or what local
	// setting the repair will change. Source and Apply are required.
	Source string
	// RequiresAdmin tells setup to show that Apply needs elevated rights.
	RequiresAdmin bool
	// RequiresRestart tells setup to show that the user must restart the
	// workstation after Apply succeeds for the fix to take effect. Setup
	// marks an unmet result as waiting for that restart if the fix is still
	// the same. If the recheck offers an automatic fix, the source must
	// match too.
	RequiresRestart bool
	Apply           func(context.Context) error
}
