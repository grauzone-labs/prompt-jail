package sandbox

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
)

// Adapters records the locally declared bindings when the command tree is
// built. An invalid binding affects only sandboxes on that backend.
type Adapters struct {
	byName map[string]adapterRegistration
}

type adapterRegistration struct {
	backend backend.Backend
	invalid error
}

// Register checks every declaration, including those without an adapter
// on this operating system. Each name must occur once, and any adapter must
// match the complete declaration. Register all backends before first use.
func (a *Adapters) Register(declared backend.Declaration, b backend.Backend) {
	name := declared.Name
	if a.byName == nil {
		a.byName = make(map[string]adapterRegistration)
	}
	_, duplicate := a.byName[name]
	if duplicate || declared.Validate() != nil || !matchesDeclaration(declared, b) {
		a.byName[name] = adapterRegistration{invalid: fmt.Errorf("invalid adapter registration for backend %q. Use a corrected build of prompt-jail", name)}
		return
	}
	a.byName[name] = adapterRegistration{backend: b}
}

// RegistrationError reports a broken binding independently of adapter
// availability, so local checks can reject the same invalid declarations.
func (a Adapters) RegistrationError(name string) error {
	return a.byName[name].invalid
}

// A nil interface means this build knows the backend but lacks an adapter.
// A typed nil is a broken registration. Do not call Declaration on it.
func matchesDeclaration(declared backend.Declaration, b backend.Backend) bool {
	if b == nil {
		return true
	}
	v := reflect.ValueOf(b)
	switch v.Kind() {
	case reflect.Pointer, reflect.Func, reflect.Map, reflect.Slice, reflect.Chan:
		if v.IsNil() {
			return false
		}
	}
	return declared.Equal(b.Declaration())
}

// Lifecycle manages records in Dir and calls the available adapters by name.
// A known backend can be unavailable on the current workstation.
type Lifecycle struct {
	Dir      string
	Adapters Adapters
}

const (
	// StatusRunning means at least one container of the sandbox is running.
	StatusRunning = "running"
	// StatusStopped means both containers are stopped.
	StatusStopped = "stopped"
	// StatusUnknown means prompt-jail could not verify the state of a sandbox.
	StatusUnknown = "unknown"

	// ReasonAdapterUnavailable means this build has no usable adapter for the backend.
	ReasonAdapterUnavailable = "adapter_unavailable"
	// ReasonStatusUnverified means a status check failed or could not run.
	ReasonStatusUnverified = "status_unverified"

	// These details distinguish failed checks without exposing backend errors.
	DetailBusy             = "busy"
	DetailLockError        = "lock_error"
	DetailNotFound         = "not_found"
	DetailIdentityMismatch = "identity_mismatch"
	DetailBackendError     = "backend_error"
	DetailCheckTimeout     = "check_timeout"
	DetailCheckSkipped     = "check_skipped"

	// NoPublicDiagnostic is the fallback when the adapter has no safe explanation.
	NoPublicDiagnostic = "no public diagnostic available"
)

// Listed pairs a sandbox record with its observed running state. A sandbox
// is running if either container runs. Unknown means prompt-jail could not
// verify the state of the recorded sandbox.
type Listed struct {
	Record
	Status         string         `json:"status"`
	StatusReason   string         `json:"status_reason,omitempty"`
	StatusDetail   string         `json:"status_detail,omitempty"`
	StatusMessage  string         `json:"status_message,omitempty"`
	AdapterProblem AdapterProblem `json:"adapter_problem,omitempty"`
}

// AdapterProblem describes why this build cannot use a recorded backend.
// An empty value means an adapter is registered, even if a status check fails.
type AdapterProblem string

const (
	MissingAdapter      AdapterProblem = "missing"
	UnrecognizedBackend AdapterProblem = "unrecognized_backend"
	InvalidRegistration AdapterProblem = "invalid_registration"
)

// Adapter availability is a local fact even if another problem prevents
// checking the sandbox. Never call an adapter with an invalid registration.
func (a Adapters) listEntry(record Record) (Listed, backend.Backend) {
	registration, known := a.byName[record.Backend]
	row := Listed{Record: record, Status: StatusUnknown}
	switch {
	case !known:
		row.AdapterProblem = UnrecognizedBackend
		row.StatusMessage = "The recorded backend is unrecognized. Check the record against a trusted backup."
	case registration.invalid != nil:
		row.AdapterProblem = InvalidRegistration
		row.StatusMessage = registration.invalid.Error() + "."
	case registration.backend == nil:
		row.AdapterProblem = MissingAdapter
	}
	if row.AdapterProblem != "" {
		row.StatusReason = ReasonAdapterUnavailable
	}
	return row, registration.backend
}

func (row *Listed) unverified(detail, message string) {
	// A lock problem can prevent a check, but it cannot change which
	// adapters this build provides. Keep both facts in the same row.
	if row.AdapterProblem == "" {
		row.StatusReason = ReasonStatusUnverified
	}
	row.StatusDetail, row.StatusMessage = detail, message
}

func (row *Listed) checkStatus(ctx context.Context, deadline time.Time, b backend.Backend) {
	if ctx.Err() != nil || !time.Now().Before(deadline) {
		row.unverified(DetailCheckSkipped, "The listing reached its 15-second limit before this check.")
		return
	}
	status, err := observeStatus(ctx, b, row.Record)
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		row.unverified(DetailCheckTimeout, "The status check timed out.")
	case errors.Is(err, backend.ErrNotFound):
		row.unverified(DetailNotFound, "")
	case errors.Is(err, backend.ErrIdentityMismatch):
		row.unverified(DetailIdentityMismatch, "")
	case err != nil:
		row.unverified(DetailBackendError, publicMessage(err))
	case status.Running:
		row.Status = StatusRunning
	default:
		row.Status = StatusStopped
	}
}

// Listing includes the readable sandbox records and issues with skipped records.
type Listing struct {
	Sandboxes    []Listed
	RecordErrors []RecordError
	RecordAdvice string
}

// List reports status without starting anything. A store failure prevents
// listing. Individual failures go in RecordErrors, even if no record loads.
// Cancellation returns the records read so far alongside the context error.
func (l Lifecycle) List(ctx context.Context) (Listing, error) {
	if err := ctx.Err(); err != nil {
		return Listing{}, err
	}
	root, err := openStateRoot(l.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return Listing{Sandboxes: []Listed{}}, nil
	}
	if err != nil {
		return Listing{}, err
	}
	defer root.Close()
	records, recordErrors, err := scanRecords(ctx, root, recordPrefix)
	if err != nil && ctx.Err() == nil {
		return Listing{}, err
	}
	listing := Listing{Sandboxes: make([]Listed, 0, len(records)), RecordErrors: recordErrors}
	for _, problem := range recordErrors {
		if problem.Kind == damaged {
			listing.RecordAdvice = restoreRecord + " " + checkBeforeMoving
			break
		}
	}
	// Keep the total wait independent of the number of unresponsive
	// sandboxes. A slow backend must not hide the remaining local records.
	checks, cancel := context.WithTimeout(ctx, 15*time.Second)
	deadline, _ := checks.Deadline()
	defer cancel()
	for _, record := range records {
		if ctx.Err() != nil {
			break
		}
		listed, b := l.Adapters.listEntry(record)
		if err := checkIdle(root, record.Name); err != nil {
			if errors.Is(err, errBusy) {
				listed.unverified(DetailBusy, "The lock is busy. Retry after the other command finishes.")
			} else {
				listed.unverified(DetailLockError, "Could not check the state store lock. Verify that .lock is a regular file owned by your account and that others cannot write to it.")
			}
		} else if b != nil {
			listed.checkStatus(checks, deadline, b)
		}
		if ctx.Err() != nil {
			break
		}
		listing.Sandboxes = append(listing.Sandboxes, listed)
	}
	for _, record := range records[len(listing.Sandboxes):] {
		listed, _ := l.Adapters.listEntry(record)
		listed.unverified(DetailCheckSkipped, "Listing cancelled before status could be verified.")
		listing.Sandboxes = append(listing.Sandboxes, listed)
	}
	return listing, ctx.Err()
}

// operationError retains the cause for errors.Is while exposing only public
// messages to callers, including cleanup and rollback diagnostics.
type operationError struct{ cause error }

func (e operationError) Unwrap() error { return e.cause }

func (e operationError) Error() string {
	switch {
	case errors.Is(e.cause, context.Canceled):
		return "the operation was cancelled"
	case errors.Is(e.cause, context.DeadlineExceeded):
		return "the operation timed out"
	}
	for _, known := range []error{backend.ErrNotFound, backend.ErrExists, backend.ErrIdentityMismatch} {
		if errors.Is(e.cause, known) {
			return known.Error()
		}
	}
	return publicMessage(e.cause)
}

// Never include a raw adapter error in the listing.
func publicMessage(err error) string {
	var diagnostic backend.PublicDiagnostic
	if errors.As(err, &diagnostic) {
		if message := strings.TrimSpace(diagnostic.PublicMessage()); message != "" {
			return message
		}
	}
	switch {
	case errors.Is(err, fs.ErrPermission):
		return "permission denied"
	case errors.Is(err, context.Canceled):
		return "status check cancelled"
	default:
		return NoPublicDiagnostic
	}
}

// Leave time for image downloads, but bound how long one unresponsive
// operation can hold a sandbox's lock. Cleanup has its own shorter deadline.
const changeTimeout = 10 * time.Minute

var (
	changeLimit  = errors.New("10-minute change limit")
	cleanupLimit = errors.New("30-second cleanup limit")
	statusLimit  = errors.New("5-second status check limit")
)

// Only name a limit when our own deadline elapsed. An adapter or caller
// can also report a shorter timeout, possibly with a private cause.
func operationFailure(ctx context.Context, err error) error {
	failure := operationError{err}
	if errors.Is(err, context.DeadlineExceeded) {
		switch limit := context.Cause(ctx); limit {
		case changeLimit, cleanupLimit, statusLimit:
			return fmt.Errorf("%w (%s)", failure, limit)
		}
	}
	return failure
}

// Create reserves a name and a fresh identifier in the state store before
// calling the backend. A partial create can then still be found and deleted.
func (l Lifecycle) Create(ctx context.Context, name backend.SandboxName, backendName string) (Record, error) {
	if err := name.Validate(); err != nil {
		return Record{}, err
	}
	b, err := l.creationAdapter(backendName)
	if err != nil {
		// Report the same blockers as a preview without creating the store.
		// On the success path the name check must still run under the lock.
		err = changeBlockers(err, previewName(l.Dir, name))
		return Record{}, fmt.Errorf("could not create sandbox %q: %w. No new record was created", name, err)
	}
	if err := ctx.Err(); err != nil {
		return Record{}, fmt.Errorf("creation ended before recording a sandbox: %w", operationFailure(ctx, err))
	}
	if err := checkChangeSupport(); err != nil {
		return Record{}, err
	}
	if err := verifyStateParents(l.Dir); err != nil {
		return Record{}, fmt.Errorf("cannot create the state store: %w", err)
	}
	if err := os.MkdirAll(l.Dir, 0700); err != nil {
		return Record{}, fmt.Errorf("could not create the state store: %w", err)
	}
	record := Record{Name: name, ID: backend.ID(strings.ToLower(rand.Text())), Backend: backendName}
	err = withLock(ctx, l.Dir, name, func(root *os.Root) error {
		if err := checkNameFree(root, name); err != nil {
			return err
		}
		if err := writeRecord(root, record); err != nil {
			return fmt.Errorf("could not write the record for sandbox %q: %w", name, err)
		}
		change, cancel := context.WithTimeoutCause(ctx, changeTimeout, changeLimit)
		defer cancel()
		err := b.Create(change, backend.SandboxRequest{ID: record.ID, Name: name})
		if err == nil {
			return nil
		}
		return recoverCreate(change, root, b, record, err)
	})
	return record, err
}

// PreviewCreate checks whether the chosen adapter is available and the name
// is free. It leaves the state store and the backend untouched.
func (l Lifecycle) PreviewCreate(name backend.SandboxName, backendName string) error {
	if err := name.Validate(); err != nil {
		return err
	}
	_, adapterErr := l.creationAdapter(backendName)
	return changeBlockers(adapterErr, previewName(l.Dir, name))
}

// ChangeBlockers preserves both failures for callers that display the
// local name check separately from the adapter check.
type ChangeBlockers struct {
	Adapter, State error
}

func (e *ChangeBlockers) Error() string {
	return fmt.Sprintf("%v. Another blocker: %v", e.Adapter, e.State)
}

func (e *ChangeBlockers) Unwrap() []error { return []error{e.Adapter, e.State} }

func changeBlockers(adapterErr, nameErr error) error {
	if adapterErr != nil && nameErr != nil {
		return &ChangeBlockers{Adapter: adapterErr, State: nameErr}
	}
	if adapterErr != nil {
		return adapterErr
	}
	return nameErr
}

func previewName(dir string, name backend.SandboxName) error {
	root, err := openStateRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	return checkNameFree(root, name)
}

// NameConflict identifies the file that reserves a name even if it is
// unreadable. A damaged record must never be replaced by create.
type NameConflict struct {
	Name    backend.SandboxName
	Path    string
	Skipped bool
}

func (e *NameConflict) Error() string {
	return fmt.Sprintf("sandbox name %q is already reserved by %q", e.Name, e.Path)
}

func checkNameFree(root *os.Root, name backend.SandboxName) error {
	fileName := recordFile(name)
	_, err := root.Lstat(fileName)
	switch {
	case err == nil:
		_, problem := readRecord(root, name)
		return &NameConflict{Name: name, Path: filepath.Join(root.Name(), fileName), Skipped: problem != nil}
	case errors.Is(err, fs.ErrNotExist):
		return nil
	default:
		return fmt.Errorf("inspect sandbox record %q: %w. Check that your account can read this file", filepath.Join(root.Name(), fileName), err)
	}
}

func (l Lifecycle) creationAdapter(name string) (backend.Backend, error) {
	if err := backend.ValidateBackendName(name); err != nil {
		return nil, err
	}
	b, err := l.adapter(name)
	if errors.Is(err, errAdapterUnavailable) {
		return nil, fmt.Errorf("%w. This prompt-jail build can only preview creation", err)
	}
	return b, err
}

var errAdapterUnavailable = errors.New("unavailable in this build")

func (l Lifecycle) adapter(name string) (backend.Backend, error) {
	entry, known := l.Adapters.byName[name]
	if !known {
		return nil, fmt.Errorf("this build does not recognize backend %q", name)
	}
	if entry.invalid != nil {
		return nil, entry.invalid
	}
	if entry.backend == nil {
		return nil, fmt.Errorf("the adapter for backend %q is %w", name, errAdapterUnavailable)
	}
	return entry.backend, nil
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
	if _, err := removeRecord(root, record.Name); err != nil {
		return fmt.Errorf("%w. Could not clear the new record: %w", createErr, err)
	}
	if identifierTaken {
		return fmt.Errorf("%w. Cleared the record for this attempt. Run the same command to get a new identifier", createErr)
	}
	return fmt.Errorf("%w. Rolled back this creation attempt. Run the same command to try again", createErr)
}

// Cleanup needs a fresh deadline even if the operation was cancelled.
func cleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(context.WithoutCancel(ctx), 30*time.Second, cleanupLimit)
}

// Target finds the record and checks whether its adapter is available. It
// checks the adapter's local declaration without contacting the backend.
func (l Lifecycle) Target(name backend.SandboxName) (Record, error) {
	return l.target(name, false)
}

// DeleteTarget checks whether a reference can be saved before previewing
// or asking for confirmation. Delete repeats the check under the lock.
func (l Lifecycle) DeleteTarget(name backend.SandboxName, options backend.DeleteOptions) (Record, error) {
	return l.target(name, !options.RemoveVolumes)
}

func (l Lifecycle) target(name backend.SandboxName, saveReference bool) (Record, error) {
	root, err := openStateRoot(l.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return Record{}, MissingRecord{Name: name}
	}
	if err != nil {
		return Record{}, err
	}
	defer root.Close()
	record, err := findRecord(root, name)
	if err != nil {
		return Record{}, err
	}
	stateErr := checkIdle(root, name)
	if stateErr == nil && saveReference {
		stateErr = checkVolumeReferenceFree(root, record)
	}
	_, adapterErr := l.adapter(record.Backend)
	if adapterErr != nil {
		adapterErr = l.unavailableAdapter(record, adapterErr)
	}
	return record, changeBlockers(adapterErr, stateErr)
}

// AdapterError identifies the record that a missing or invalid adapter
// prevented the caller from using.
type AdapterError struct {
	UnknownBackend bool
	Record         Record
	Path           string
	cause          error
}

func (e *AdapterError) Error() string { return e.cause.Error() }
func (e *AdapterError) Unwrap() error { return e.cause }

func (l Lifecycle) unavailableAdapter(record Record, err error) error {
	_, known := l.Adapters.byName[record.Backend]
	return &AdapterError{UnknownBackend: !known, Record: record, Path: filepath.Join(l.Dir, recordFile(record.Name)), cause: err}
}

func findRecord(root *os.Root, name backend.SandboxName) (Record, error) {
	record, problem := readRecord(root, name)
	if problem == nil {
		return record, nil
	}
	if errors.Is(problem, fs.ErrNotExist) {
		return Record{}, MissingRecord{Name: name}
	}
	return Record{}, *problem
}

// MissingRecord distinguishes a missing local record from a backend's
// report that a recorded sandbox no longer exists.
type MissingRecord struct{ Name backend.SandboxName }

func (e MissingRecord) Error() string {
	return fmt.Sprintf("no sandbox named %q is recorded on this workstation", e.Name)
}

// change locks this name from record lookup through the backend call
// and any cleanup. Other processes can change unrelated sandboxes.
func (l Lifecycle) change(ctx context.Context, name backend.SandboxName, action func(context.Context, *os.Root, Record, backend.Backend) error) (Record, error) {
	// A busy name may belong to a backend this build cannot use. Report
	// both problems promptly, but never act on the unlocked record.
	beforeWait := func(root *os.Root) error {
		current, err := findRecord(root, name)
		if err != nil {
			return nil // The writer may still be publishing the record.
		}
		if _, err := l.adapter(current.Backend); err != nil {
			return changeBlockers(l.unavailableAdapter(current, err), lockBusy(name, ""))
		}
		return nil
	}
	var record Record
	err := withLockCheck(ctx, l.Dir, name, beforeWait, func(root *os.Root) error {
		var err error
		record, err = findRecord(root, name)
		if err != nil {
			return err
		}
		b, err := l.adapter(record.Backend)
		if err != nil {
			return l.unavailableAdapter(record, err)
		}
		change, cancel := context.WithTimeoutCause(ctx, changeTimeout, changeLimit)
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
	ctx, cancel := context.WithTimeoutCause(ctx, 5*time.Second, statusLimit)
	defer cancel()
	status, err := b.Status(ctx, record.ID)
	if err != nil {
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
		return fmt.Errorf("%w. Cannot confirm which sandbox to stop: %w. The sandbox may still be running. Verify its identity on the backend before stopping it", cause, err)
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
		return failedCheck(fmt.Errorf("could not confirm that the sandbox stopped: %w. It may still be running. Verify its identity before taking further action", err))
	}
	if status.Running {
		return recoverWith(RetryStop, errors.New("the sandbox is still running"))
	}
	return nil
}

func stoppedStartError(cause error) error {
	return recoverWith(RetryStart, fmt.Errorf("the sandbox is stopped: %w", cause))
}

// Stop stops the recorded sandbox and keeps its record.
func (l Lifecycle) Stop(ctx context.Context, name backend.SandboxName) (Record, error) {
	return l.change(ctx, name, func(ctx context.Context, _ *os.Root, record Record, b backend.Backend) error {
		if _, err := observeStatus(ctx, b, record); err != nil {
			return statusError(err)
		}
		if err := b.Stop(ctx, record.ID, record.Name); err != nil {
			return statusError(operationFailure(ctx, err))
		}
		// Stop succeeded. Give the final status check its own five seconds
		// even if cancellation or the change deadline raced with success.
		return verifyStopped(context.WithoutCancel(ctx), record, b)
	})
}

// Deletion distinguishes removing an observed sandbox from clearing a
// record after the sandbox disappeared. Both can leave retained volumes.
type Deletion struct {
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
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return recoverWith(CheckStatus, fmt.Errorf("%w. The record was kept. Deletion may be incomplete. Check the backend for remaining volumes before retrying", operationFailure(ctx, err)))
			}
			return operationFailure(ctx, err)
		}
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
		removed, err := finishDelete(root, record, saveReference)
		if err == nil {
			result.SandboxDeleted = !sandboxGone && !absent
			result.RetainedVolumesRemoved = sandboxGone && options.RemoveVolumes && !absent
			if saveReference {
				result.VolumeReference = filepath.Join(l.Dir, record.VolumeReferenceFile())
			}
			return nil
		}
		if !removed {
			if saveReference {
				return recoverWith(RetryDelete, fmt.Errorf("%w. The sandbox is absent from the backend. The record was kept", err))
			}
			return recoverWith(RetryDelete, err)
		}
		if !saveReference {
			return fmt.Errorf("%w. The sandbox and its volumes are absent from the backend", err)
		}
		return fmt.Errorf("%w. The sandbox is absent from the backend. Any volumes it had remain there", err)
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
