package sandbox

// RecoveryStep describes the next safe operation after a lifecycle failure.
// The caller chooses how to explain or invoke it.
type RecoveryStep uint8

const (
	CheckStatus RecoveryStep = iota + 1
	VerifyIdentity
	RetryStart
	RetryStop
	RetryDelete
	RetryCleanup
	LocateLock
	CheckStateDirectory
	RetryCreate
	// CheckBeforeNameReuse means the record was removed but its directory
	// could not be synced. A retry by name could affect another sandbox.
	CheckBeforeNameReuse
)

// RecordRemoval reports what this command did to the active record.
// Moving it to a volume reference also frees the name.
type RecordRemoval uint8

const (
	RecordNotRemoved RecordRemoval = iota
	RecordRemoved
	// RecordRemovalUnsynced means the name is free now, but syncing the
	// directory failed. The change may not survive a crash.
	RecordRemovalUnsynced
)

// A failed sync after removing the record takes precedence over the
// usual recovery step for either a rollback or a deletion.
func (removal RecordRemoval) recoveryStep(otherwise RecoveryStep) RecoveryStep {
	if removal == RecordRemovalUnsynced {
		return CheckBeforeNameReuse
	}
	return otherwise
}

// RecoveryError preserves the original error for errors.Is and errors.As.
type RecoveryError struct {
	Next RecoveryStep
	// Rollback reports removal of a published record during create recovery.
	Rollback RecordRemoval
	cause    error
}

func (e *RecoveryError) Error() string { return e.cause.Error() }
func (e *RecoveryError) Unwrap() error { return e.cause }

func recoverWith(next RecoveryStep, cause error) error {
	return &RecoveryError{Next: next, cause: cause}
}
