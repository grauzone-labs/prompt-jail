package sandbox

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
)

// Lifecycle manages records in Dir and calls the available adapters by name.
// A known backend can be unavailable on the current workstation.
type Lifecycle struct {
	Dir      string
	Adapters Adapters
}

// operationError retains the cause for errors.Is while exposing only public
// messages to callers, including cleanup and rollback diagnostics.
type operationError struct {
	cause      error
	diagnostic string // empty if the adapter supplied no safe explanation
}

func (e operationError) Unwrap() error { return e.cause }

func (e operationError) Error() string {
	if e.diagnostic == "" {
		return NoPublicDiagnostic
	}
	return e.diagnostic
}

// An empty message means there is no public explanation. Never use raw adapter errors.
func publicMessage(err error) string {
	var diagnostic backend.PublicDiagnostic
	if errors.As(err, &diagnostic) {
		if message := strings.TrimSpace(diagnostic.PublicMessage()); message != "" {
			return message
		}
	}
	if errors.Is(err, fs.ErrPermission) {
		return "permission denied"
	}
	return ""
}

// Lifecycle deadlines also supply the limits shown in command help.
// A change allows time for image downloads. Cleanup has its own budget.
const (
	LockTimeout    = 10 * time.Second
	ChangeTimeout  = 10 * time.Minute
	CleanupTimeout = 30 * time.Second
	StatusTimeout  = 5 * time.Second
	ListTimeout    = 15 * time.Second
)

var (
	changeLimit  = fmt.Errorf("%d-minute change limit", ChangeTimeout/time.Minute)
	cleanupLimit = fmt.Errorf("%d-second cleanup limit", CleanupTimeout/time.Second)
	statusLimit  = fmt.Errorf("%d-second status check limit", StatusTimeout/time.Second)
)

func operationFailure(ctx context.Context, err error) operationError {
	return operationError{cause: err, diagnostic: operationDiagnostic(ctx, err)}
}

func operationDiagnostic(ctx context.Context, err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		// Only name a limit when our own deadline elapsed.
		switch limit := context.Cause(ctx); limit {
		case changeLimit, cleanupLimit, statusLimit:
			return fmt.Sprintf("the operation timed out (%s)", limit)
		}
		return "the operation timed out"
	case errors.Is(err, context.Canceled):
		return "the operation was cancelled"
	}
	for _, known := range []error{backend.ErrNotFound, backend.ErrExists, backend.ErrIdentityMismatch} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	return publicMessage(err)
}

// createError records the outcome of this attempt, independently of any
// nested creation errors returned by the backend. A successful rename
// counts as publication even if rollback later removes the record.
type createError struct {
	name         backend.SandboxName
	cause        error
	wasPublished bool
}

func (e *createError) Error() string {
	if e.wasPublished {
		return e.cause.Error()
	}
	return fmt.Sprintf("could not create sandbox %q: %v %s", e.name, PunctuateError(e.cause), NoNewRecord)
}

func (e *createError) Unwrap() error { return e.cause }

// CreationBlocker returns the cause only if the local record was never published.
func CreationBlocker(err error) error {
	if failure, ok := errors.AsType[*createError](err); ok && !failure.wasPublished {
		return failure.cause
	}
	return nil
}

// Create reserves a name and a fresh identifier in the state store before
// calling the backend. A partial create can then still be found and deleted.
func (l Lifecycle) Create(ctx context.Context, name backend.SandboxName, backendName string) (record Record, err error) {
	var wasPublished bool
	defer func() {
		if err != nil {
			err = &createError{name: name, cause: err, wasPublished: wasPublished}
		}
	}()
	if err := name.Validate(); err != nil {
		return Record{}, err
	}
	b, err := l.creationAdapter(backendName)
	if err != nil {
		// Report the same blockers as a preview without creating the store.
		// On the success path the name check must still run under the lock.
		return Record{}, changeBlockers(err, previewName(l.Dir, name))
	}
	if err := ctx.Err(); err != nil {
		return Record{}, fmt.Errorf("creation ended before recording a sandbox: %w", operationFailure(ctx, err))
	}
	if err := checkChangeSupport(); err != nil {
		return Record{}, err
	}
	if err := verifyStateParents(l.Dir); err != nil {
		return Record{}, fmt.Errorf("cannot create the state store: %w", pathCause(err))
	}
	if err := os.MkdirAll(l.Dir, 0700); err != nil {
		return Record{}, recoverWith(CheckStateDirectory, fmt.Errorf("could not create the state store: %w", pathCause(err)))
	}
	record = Record{Name: name, ID: backend.ID(strings.ToLower(rand.Text())), Backend: backendName}
	err = withLock(ctx, l.Dir, name, func(root *os.Root) error {
		if err := checkNameFree(root, name); err != nil {
			return err
		}
		var writeErr error
		wasPublished, writeErr = writeRecord(root, record)
		if writeErr != nil {
			return fmt.Errorf("could not write the record for sandbox %q: %w", name, writeErr)
		}
		change, cancel := context.WithTimeoutCause(ctx, ChangeTimeout, changeLimit)
		defer cancel()
		err := b.Create(change, backend.SandboxRequest{ID: record.ID, Name: name})
		if err == nil {
			return nil
		}
		return recoverCreate(change, root, b, record, err)
	})
	return record, err
}

func recoverCreate(ctx context.Context, root *os.Root, b backend.Backend, record Record, cause error) error {
	createErr := fmt.Errorf("could not create sandbox %q: %w", record.Name, operationFailure(ctx, cause))
	// A duplicate identifier belongs to another sandbox. Leave it alone.
	identifierTaken := errors.Is(cause, backend.ErrExists)
	if !identifierTaken {
		cleanup, cancel := cleanupContext(ctx)
		defer cancel()
		// Status can be absent while the failed attempt still owns volumes.
		// The adapter must also verify their labels at deletion time.
		_, err := observeStatus(cleanup, b, record)
		if err == nil || errors.Is(err, backend.ErrNotFound) {
			err = b.Delete(cleanup, record.ID, record.Name, backend.DeleteOptions{RemoveVolumes: true})
			if err != nil {
				err = operationFailure(cleanup, err)
			}
		}
		if errors.Is(err, backend.ErrIdentityMismatch) {
			return recoverWith(VerifyIdentity, fmt.Errorf("%w. Cleanup refused: %w. The record was kept", createErr, err))
		}
		if err != nil && !errors.Is(err, backend.ErrNotFound) {
			return recoverWith(RetryCleanup, fmt.Errorf("%w. Cleanup failed: %w. The record was kept", createErr, err))
		}
	}
	removal, err := removeRecord(root, record.Name)
	if err != nil {
		return &RecoveryError{
			Next:     removal.recoveryStep(CheckStateDirectory),
			Rollback: removal,
			cause:    fmt.Errorf("%w Rollback: %w", PunctuateError(createErr), err),
		}
	}
	outcome := "Rolled back this creation attempt"
	if identifierTaken {
		outcome = "Cleared the record for this attempt"
	}
	return &RecoveryError{Next: RetryCreate, Rollback: removal, cause: fmt.Errorf("%w. %s", createErr, outcome)}
}

// Cleanup needs a fresh deadline even if the operation was cancelled.
func cleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(context.WithoutCancel(ctx), CleanupTimeout, cleanupLimit)
}

// change locks this name from record lookup through the backend call
// and any cleanup. Other processes can change unrelated sandboxes.
func (l Lifecycle) change(ctx context.Context, name backend.SandboxName, action func(context.Context, *os.Root, Record, backend.Backend) error) (Record, error) {
	// Even when the lock is unavailable, an existing record can explain
	// another blocker. Never act on that unlocked snapshot.
	checkAdapter := func(root *os.Root) error {
		current, err := findRecord(root, name)
		if err != nil {
			return nil // The writer may still be publishing the record.
		}
		if _, err := l.Adapters.lookup(current.Backend); err != nil {
			return l.unavailableAdapter(current, err)
		}
		return nil
	}
	var record Record
	err := withLockCheck(ctx, l.Dir, name, checkAdapter, func(root *os.Root) error {
		var err error
		record, err = findRecord(root, name)
		if err != nil {
			return err
		}
		b, err := l.Adapters.lookup(record.Backend)
		if err != nil {
			return l.unavailableAdapter(record, err)
		}
		change, cancel := context.WithTimeoutCause(ctx, ChangeTimeout, changeLimit)
		defer cancel()
		return action(change, root, record, b)
	})
	if record.Name == "" && errors.Is(err, fs.ErrNotExist) {
		err = MissingRecord{Name: name}
	}
	return record, err
}

// Start verifies the observed identity and network before starting the
// sandbox, then verifies them again while it runs. It attempts to stop a
// running sandbox if its network check fails, or if starting or verifying the
// result of Start fails. Cleanup only stops a sandbox whose identity it
// can confirm, because the identifier may now refer to another sandbox.
func (l Lifecycle) Start(ctx context.Context, name backend.SandboxName) (Record, error) {
	return l.change(ctx, name, func(ctx context.Context, _ *os.Root, record Record, b backend.Backend) error {
		before, err := observeStatus(ctx, b, record)
		if err != nil {
			return statusError(err)
		}
		if err := checkNetwork(record, before); err != nil {
			if before.Running {
				return stopAfterFailedStart(ctx, record, b, err)
			}
			return stoppedStartError(err)
		}
		if err := b.Start(ctx, record.ID, record.Name); err != nil {
			if errors.Is(err, backend.ErrIdentityMismatch) {
				return statusError(operationFailure(ctx, err))
			}
			return stopAfterFailedStart(ctx, record, b, operationFailure(ctx, err))
		}
		if err := checkRunningNetwork(ctx, record, b); err != nil {
			// Even a mismatch can be transient. Cleanup checks the identity
			// independently and refuses to stop a possible replacement.
			return stopAfterFailedStart(ctx, record, b, err)
		}
		return nil
	})
}

func checkRunningNetwork(ctx context.Context, record Record, b backend.Backend) error {
	status, err := observeStatus(ctx, b, record)
	if err != nil {
		return err
	}
	if !status.Running {
		return fmt.Errorf("sandbox %q did not stay running", record.Name)
	}
	return checkNetwork(record, status)
}

// observeStatus reads the current state and verifies the identity labels.
func observeStatus(ctx context.Context, b backend.Backend, record Record) (backend.Status, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, StatusTimeout, statusLimit)
	defer cancel()
	status, err := b.Status(ctx, record.ID)
	if err != nil {
		// An adapter may report cancellation when a deadline expires.
		// Keep its error, but report the timeout that ended this check.
		if errors.Is(err, context.Canceled) && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			err = errors.Join(context.DeadlineExceeded, err)
		}
		return backend.Status{}, fmt.Errorf("could not read the status of sandbox %q: %w", record.Name, operationFailure(ctx, err))
	}
	if status.ID != record.ID || status.Name != record.Name {
		return backend.Status{}, fmt.Errorf("%w for sandbox %q (identifier %q): the backend labels do not match this record. Check the backend's sandbox labels before retrying", backend.ErrIdentityMismatch, record.Name, record.ID)
	}
	return status, nil
}

func checkNetwork(record Record, status backend.Status) error {
	// Network.Check describes unknown peers by their backend-supplied names.
	// Keep those details in adapter tests and report the required topology here.
	if status.Network.Check() != nil {
		return fmt.Errorf("the network check failed for sandbox %q. The gateway must be the agent container's only peer and the only container with outbound access. Check the backend's network setup", record.Name)
	}
	return nil
}

func stopAfterFailedStart(ctx context.Context, record Record, b backend.Backend, cause error) error {
	stop, cancel := cleanupContext(ctx)
	defer cancel()
	// Start can report an error after it changed the backend. Recheck
	// under the cleanup deadline even if the caller was cancelled.
	if _, err := observeStatus(stop, b, record); err != nil {
		if errors.Is(err, backend.ErrNotFound) {
			return statusError(fmt.Errorf("%w. %w", cause, err))
		}
		if errors.Is(cause, backend.ErrIdentityMismatch) && errors.Is(err, backend.ErrIdentityMismatch) {
			return recoverWith(VerifyIdentity, fmt.Errorf("%w. The identity still does not match. The sandbox may still be running", cause))
		}
		return recoverWith(VerifyIdentity, fmt.Errorf("%w. Cannot confirm which sandbox to stop: %w. The sandbox may still be running", cause, err))
	}
	if err := b.Stop(stop, record.ID, record.Name); err != nil {
		if errors.Is(err, backend.ErrIdentityMismatch) {
			return statusError(fmt.Errorf("%w. The sandbox may still be running: %w", cause, operationFailure(stop, err)))
		}
		if errors.Is(err, backend.ErrNotFound) {
			return recoverWith(RetryDelete, fmt.Errorf("%w. The backend no longer has the sandbox", cause))
		}
		return recoverWith(RetryStop, fmt.Errorf("%w. Stopping the sandbox also failed: %w. It may still be running", cause, operationFailure(stop, err)))
	}
	if err := verifyStopped(stop, record, b); err != nil {
		return fmt.Errorf("%w. Cleanup check failed: %w", cause, err)
	}
	return stoppedStartError(cause)
}

// A mismatch requires checking both labels before any further changes.
func failedCheck(err error) error {
	if errors.Is(err, backend.ErrIdentityMismatch) {
		return recoverWith(VerifyIdentity, err)
	}
	return recoverWith(CheckStatus, err)
}

func verifyStopped(ctx context.Context, record Record, b backend.Backend) error {
	status, err := observeStatus(ctx, b, record)
	if err != nil {
		return failedCheck(fmt.Errorf("%w The sandbox may still be running. Verify its identity before taking further action", PunctuateError(err)))
	}
	if status.Running {
		return recoverWith(RetryStop, errors.New("the sandbox is still running"))
	}
	return nil
}

func stoppedStartError(cause error) error {
	return recoverWith(RetryStart, fmt.Errorf("the sandbox is stopped: %w", cause))
}

// Keep the backend failure and the result of the independent status check.
type stopFailure struct {
	cause operationError
	check error
}

func (e stopFailure) Unwrap() []error { return []error{e.cause, e.check} }

func (e stopFailure) Error() string {
	if e.cause.diagnostic == "" {
		return e.check.Error() + ". The backend reported an error while stopping the sandbox"
	}
	return e.check.Error() + ". Stop failed: " + e.cause.Error()
}

// Stop stops the recorded sandbox and keeps its record.
func (l Lifecycle) Stop(ctx context.Context, name backend.SandboxName) (Record, error) {
	return l.change(ctx, name, func(ctx context.Context, _ *os.Root, record Record, b backend.Backend) error {
		if _, err := observeStatus(ctx, b, record); err != nil {
			return statusError(err)
		}
		err := b.Stop(ctx, record.ID, record.Name)
		if errors.Is(err, backend.ErrIdentityMismatch) || errors.Is(err, backend.ErrNotFound) {
			return statusError(operationFailure(ctx, err))
		}
		// Even a failed Stop may have stopped one or both containers.
		// Give the final check its own StatusTimeout even if the change was
		// cancelled or timed out. A confirmed stop cannot erase an error.
		check := verifyStopped(context.WithoutCancel(ctx), record, b)
		if err == nil {
			return check
		}
		cause := operationFailure(ctx, err)
		if check != nil {
			return stopFailure{cause, check}
		}
		return recoverWith(CheckStatus, fmt.Errorf("the sandbox is stopped, but the backend reported an error: %w", cause))
	})
}

// Deletion distinguishes removing an observed sandbox from clearing a
// record after the sandbox disappeared. Both can leave retained volumes.
// Completed steps are reported even when a later step fails.
type Deletion struct {
	RecordRemoval          RecordRemoval
	SandboxDeleted         bool
	RetainedVolumesRemoved bool
	VolumeReference        string
}

// Delete removes the confirmed sandbox. An unused identifier needs no reference.
func (l Lifecycle) Delete(ctx context.Context, confirmed Record, options backend.DeleteOptions) (Deletion, error) {
	var result Deletion
	_, err := l.change(ctx, confirmed.Name, func(ctx context.Context, root *os.Root, record Record, b backend.Backend) error {
		if record != confirmed {
			return recoverWith(RetryDelete, fmt.Errorf("sandbox %q changed since confirmation", confirmed.Name))
		}
		_, statusErr := observeStatus(ctx, b, record)
		sandboxGone := errors.Is(statusErr, backend.ErrNotFound)
		if statusErr != nil && !sandboxGone {
			return failedCheck(fmt.Errorf("%w. Deletion stopped before changing the sandbox or its record", statusErr))
		}
		if !options.RemoveVolumes {
			if err := checkVolumeReferenceFree(root, record); err != nil {
				return fmt.Errorf("%w. Nothing was deleted", err)
			}
		}
		err := b.Delete(ctx, record.ID, record.Name, options)
		absent := errors.Is(err, backend.ErrNotFound)
		if err != nil && !absent {
			if errors.Is(err, backend.ErrIdentityMismatch) {
				return recoverWith(VerifyIdentity, fmt.Errorf("%w. The record was kept", operationFailure(ctx, err)))
			}
			return recoverWith(CheckStatus, fmt.Errorf("%w. The record was kept. Deletion may be incomplete. Check the backend for remaining volumes before retrying", operationFailure(ctx, err)))
		}
		result.SandboxDeleted = !sandboxGone && !absent
		result.RetainedVolumesRemoved = sandboxGone && options.RemoveVolumes && !absent
		saveReference := !options.RemoveVolumes && !absent
		// The lock excludes other lifecycle commands, but an external editor
		// may have changed the record during the backend operation.
		if current, problem := readRecord(root, record.Name); problem != nil || current != record {
			reason := "the record changed during deletion"
			if problem != nil {
				reason = "could not recheck the record after deletion: " + problem.Error()
			}
			outcome := "The sandbox and its volumes are absent from the backend"
			if saveReference {
				outcome = "Any volumes remain on the backend. No volume reference was saved"
			}
			return recoverWith(VerifyIdentity, fmt.Errorf("%s. %s for identifier %q on backend %q. No local file was moved or removed", reason, outcome, record.ID, record.Backend))
		}
		result.RecordRemoval, err = finishDelete(root, record, saveReference)
		if saveReference && result.RecordRemoval != RecordNotRemoved {
			result.VolumeReference = filepath.Join(l.Dir, record.VolumeReferenceFile())
		}
		if err == nil {
			return nil
		}
		if saveReference {
			err = fmt.Errorf("%w. The sandbox is absent from the backend. Any volumes it had remain there", err)
		} else {
			err = fmt.Errorf("%w. The sandbox and its volumes are absent from the backend", err)
		}
		if result.RecordRemoval == RecordNotRemoved {
			err = fmt.Errorf("%w. The record was kept", err)
		}
		return recoverWith(result.RecordRemoval.recoveryStep(RetryDelete), err)
	})
	return result, err
}

func statusError(cause error) error {
	if errors.Is(cause, context.Canceled) || errors.Is(cause, context.DeadlineExceeded) {
		return recoverWith(CheckStatus, fmt.Errorf("%w. The record was kept", cause))
	}
	if errors.Is(cause, backend.ErrIdentityMismatch) {
		return recoverWith(VerifyIdentity, cause)
	}
	if errors.Is(cause, backend.ErrNotFound) {
		return recoverWith(RetryDelete, cause)
	}
	return cause
}
