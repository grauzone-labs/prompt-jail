package cli

import (
	"errors"
	"fmt"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
	"github.com/grauzone-labs/prompt-jail/internal/sandbox"
)

const (
	missingAdapterLabel  = "missing adapter"
	refreshForLabels     = `Run "prompt-jail list". Match the name and identifier to the backend labels.`
	refreshIdentifier    = `Run "prompt-jail list" again before using the identifier.`
	manualVolumeWarning  = "Manual recovery creates no volume reference."
	manualRecoveryHelp   = manualVolumeWarning + ` See "prompt-jail delete --help".`
	manualRecoveryLabels = "If you choose manual recovery, match both backend labels to this record."
	manualRecoveryCheck  = "You may move the record only after confirming the sandbox is gone."
	manualAfterBlocker   = `See "prompt-jail delete --help" for recovery precautions.`
	labelKeyAdvice       = "If needed, ask the backend administrator for the label keys."
	stateLocationAdvice  = `Run "prompt-jail list --help" and see the state directory below the options`
	backendLookup        = backendNamesHint + "."
)

func withRecovery(err error, name backend.SandboxName) error {
	var recovery *sandbox.RecoveryError
	if !errors.As(err, &recovery) {
		return err
	}
	var advice string
	switch recovery.Next {
	case sandbox.VerifyIdentity:
		advice = `Run "prompt-jail list --help" for the identity checks before making changes`
	case sandbox.LocateLock:
		advice = stateLocationAdvice
	case sandbox.CheckStateDirectory:
		advice = stateLocationAdvice + `. Check the directory and run "prompt-jail list" before retrying`
	case sandbox.CheckStatus:
		advice = `Run "prompt-jail list" to check the status before retrying`
	case sandbox.RetryCreate:
		advice = "Run the same command to try again with a new identifier"
	case sandbox.RetryStart:
		advice = fmt.Sprintf(`Once the cause is resolved, run "prompt-jail start %s" to retry`, name)
	case sandbox.RetryStop:
		advice = fmt.Sprintf(`Run "prompt-jail stop %s" to try stopping it again`, name)
	case sandbox.RetryDelete:
		advice = fmt.Sprintf(`Run "prompt-jail delete %s" again after checking the identifier`, name)
	case sandbox.RetryCleanup:
		advice = fmt.Sprintf(`Run "prompt-jail delete %s --volumes" to retry cleanup`, name)
	default:
		return err
	}
	return fmt.Errorf("%w %s", sandbox.PunctuateError(err), advice)
}

func labelLookup(record sandbox.Record) []string {
	return []string{
		fmt.Sprintf("Look up identifier %q on backend %q.", record.ID, record.Backend),
		fmt.Sprintf("Check that the name label stores the sandbox name %q.", record.Name),
		labelKeyAdvice,
	}
}

func administratorCheck(record sandbox.Record) []string {
	return []string{
		"The backend that created the sandbox stores its name and identifier as labels.",
		"Ask the backend administrator to verify both labels.",
		fmt.Sprintf("The record gives the identifier as %q.", record.ID),
		fmt.Sprintf("It gives the name as %q.", record.Name),
	}
}

// Keep each adapter problem's listing and retry guidance together. A lookup
// needs a current identifier, unlike checking the available backend names.
type adapterHint struct {
	label      string
	advice     string
	retryWhen  string
	labelSteps func(sandbox.Record) []string
}

var adapterHints = map[sandbox.AdapterProblem]adapterHint{
	sandbox.MissingAdapter: {
		label:      missingAdapterLabel,
		retryWhen:  "once an adapter is available and both labels match.",
		labelSteps: labelLookup,
	},
	sandbox.UnrecognizedBackend: {
		label:      "unrecognized backend",
		advice:     sandbox.UnknownBackendAdvice,
		retryWhen:  "only after the backend and both labels match the current record.",
		labelSteps: administratorCheck,
	},
	sandbox.InvalidRegistration: {
		label:     "invalid adapter registration",
		advice:    sandbox.CorrectedBuildAdvice,
		retryWhen: "with a corrected build once both labels match.",
	},
}

// JSON already includes the adapter diagnostic. Append only the lookup steps.
func listAdapterSteps(row sandbox.Listed) []string {
	var steps []string
	if row.AdapterProblem == sandbox.UnrecognizedBackend {
		steps = append(steps, backendLookup)
		if row.StatusDetail == sandbox.DetailBusy {
			return append(steps, "After a fresh listing, ask the backend administrator to verify both labels.")
		}
	}
	if labelSteps := adapterHints[row.AdapterProblem].labelSteps; labelSteps != nil && row.StatusDetail != sandbox.DetailBusy {
		steps = append(steps, labelSteps(row.Record)...)
	}
	return steps
}

// A manual move would prevent a later delete with --volumes. Only offer
// it for an explicit keep-volumes policy with no other blocker.
type recordRecovery uint8

const (
	retryChange recordRecovery = iota
	retryWithVolumes
	resolveDeleteBlocker
	allowManualRecovery
)

func (r lifecycleResult) recoveryFor(err error) recordRecovery {
	options, deleting := r.deleteOptions()
	if !deleting {
		return retryChange
	}
	if options.RemoveVolumes {
		return retryWithVolumes
	}
	if _, blocked := errors.AsType[*sandbox.ChangeBlockers](err); blocked || errors.Is(err, sandbox.ErrBusy) {
		return resolveDeleteBlocker
	}
	return allowManualRecovery
}

const keepUntilVerified = "Keep the record in place until you have verified the backend and both labels."

// An unrecognized backend needs an administrator check instead of a
// direct label lookup. Keep the two sets of follow-up steps side by side.
var recoverySteps = [...]struct {
	afterLookup, afterAdminCheck []string
}{
	retryChange: {
		afterAdminCheck: []string{keepUntilVerified},
	},
	retryWithVolumes: {
		afterAdminCheck: []string{"Keep the record in place. Verify the backend and both labels before attempting to remove volumes."},
	},
	resolveDeleteBlocker: {
		afterLookup:     []string{manualAfterBlocker},
		afterAdminCheck: []string{keepUntilVerified, manualAfterBlocker},
	},
	allowManualRecovery: {
		afterLookup:     []string{manualRecoveryHelp, manualRecoveryLabels, manualRecoveryCheck},
		afterAdminCheck: []string{manualRecoveryHelp, "Only move the record if the backend and labels match and the sandbox is gone."},
	},
}

func (r lifecycleResult) recordAdvice(err error) []string {
	problem, hasAdapterError := errors.AsType[*sandbox.AdapterError](err)
	if errors.Is(err, sandbox.ErrBusy) {
		// A preview may show the scanned identifier even with a working adapter.
		if !hasAdapterError && r.ID == "" {
			return nil
		}
		steps := []string{sandbox.BusyIdentifierWarning, refreshForLabels}
		if hasAdapterError {
			steps = append(steps, r.recoveryFor(err).busyAdvice(problem)...)
		}
		return steps
	}
	if !hasAdapterError {
		return nil
	}
	return r.recoveryFor(err).adapterAdvice(problem)
}

// A busy record may already belong to a different sandbox. Defer label
// lookups and manual recovery until a fresh listing can confirm the record.
func (mode recordRecovery) busyAdvice(problem *sandbox.AdapterError) []string {
	code := problem.Problem()
	retryWhen := adapterHints[code].retryWhen
	if mode == retryChange && code == sandbox.MissingAdapter {
		return []string{fmt.Sprintf("Keep the record at %q. Retry %s", problem.Path, retryWhen)}
	}
	advice := []string{fmt.Sprintf("Keep the record at %q for a later retry.", problem.Path)}
	if code == sandbox.UnrecognizedBackend {
		advice = append(advice, sandbox.UnknownBackendAdvice)
	}
	if mode == retryWithVolumes {
		return append(advice, "Retry with --volumes "+retryWhen)
	}
	advice = append(advice, "Retry "+retryWhen)
	return append(advice, recoverySteps[mode].afterLookup...)
}

func (mode recordRecovery) adapterAdvice(problem *sandbox.AdapterError) []string {
	record := problem.Record
	advice := []string{fmt.Sprintf("The record is at %q.", problem.Path)}
	if problem.Problem() == sandbox.UnrecognizedBackend {
		advice = append(advice, sandbox.UnknownBackendAdvice, backendLookup)
		advice = append(advice, administratorCheck(record)...)
		return append(advice, recoverySteps[mode].afterAdminCheck...)
	}
	retryWhen := adapterHints[problem.Problem()].retryWhen
	retry := "prompt-jail delete " + string(record.Name)
	switch mode {
	case retryChange:
		advice = append(advice, "Keep the record. Retry "+retryWhen)
	case retryWithVolumes:
		advice = append(advice, "Keep the record. This build cannot remove the volumes.", fmt.Sprintf("Retry %q %s", retry+" --volumes", retryWhen))
	case resolveDeleteBlocker, allowManualRecovery:
		advice = []string{
			fmt.Sprintf("Keep the record at %q for a later retry.", problem.Path),
			fmt.Sprintf("Retry %q %s", retry, retryWhen),
		}
	}
	advice = append(advice, labelLookup(record)...)
	return append(advice, recoverySteps[mode].afterLookup...)
}
