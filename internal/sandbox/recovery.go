package sandbox

// RecoveryStep describes the next safe operation after a lifecycle failure.
// The caller chooses how to explain or invoke it.
type RecoveryStep uint8

const (
	CheckStatus RecoveryStep = iota + 1
	LocateLock
	VerifyIdentity
	RetryStart
	RetryStop
	RetryDelete
	RetryCleanup
)

// RecoveryError preserves the original error for errors.Is and errors.As.
type RecoveryError struct {
	Next  RecoveryStep
	cause error
}

func (e *RecoveryError) Error() string { return e.cause.Error() }
func (e *RecoveryError) Unwrap() error { return e.cause }

func recoverWith(next RecoveryStep, cause error) error {
	return &RecoveryError{Next: next, cause: cause}
}
