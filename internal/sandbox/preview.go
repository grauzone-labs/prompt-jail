package sandbox

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
)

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
		return storeReadError{err}
	}
	defer root.Close()
	// A pending create can both reserve the name and hold the lock.
	// Report both without creating a lock file or waiting for the writer.
	nameErr := checkNameFree(root, name)
	if nameErr == nil {
		return checkIdle(root, name)
	}
	if conflict, ok := errors.AsType[*NameConflict](nameErr); ok {
		conflict.LockErr = checkIdle(root, name)
	}
	return nameErr
}

// NameConflict identifies the file that reserves a name even if it is
// unreadable. A damaged record must never be replaced by create.
type NameConflict struct {
	Name    backend.SandboxName
	Path    string
	Skipped bool
	// A lock failure is independent of the reservation. Callers must
	// still resolve the name conflict after the lock becomes available.
	LockErr error
}

func (e *NameConflict) Error() string {
	message := fmt.Sprintf("sandbox name %q is already reserved by %q", e.Name, e.Path)
	if e.LockErr != nil {
		message += ". Another blocker: " + e.LockErr.Error()
	}
	return message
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
		return storeReadError{fmt.Errorf("inspect sandbox record %q: %w. Check that your account can read this file", filepath.Join(root.Name(), fileName), pathCause(err))}
	}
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
		return Record{}, storeReadError{err}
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
	_, adapterErr := l.Adapters.lookup(record.Backend)
	if adapterErr != nil {
		adapterErr = l.unavailableAdapter(record, adapterErr)
	}
	return record, changeBlockers(adapterErr, stateErr)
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

// PreviewBlockers reports the same adapter category and cause as List.
// If both checks fail, the adapter blocker comes first, as in the text.
// Only preview failures have codes. Input validation errors are reported
// separately by the CLI before it runs a preview.
func PreviewBlockers(err error) ([]string, AdapterProblem) {
	if err == nil {
		return nil, ""
	}
	problem := AdapterProblemOf(err)
	var codes []string
	if problem != "" {
		codes = append(codes, ReasonAdapterUnavailable)
	}
	var both *ChangeBlockers
	if errors.As(err, &both) {
		err = both.State
	}
	if conflict, ok := errors.AsType[*NameConflict](err); ok {
		codes = append(codes, BlockNameConflict)
		err = conflict.LockErr
	}
	if code := stateBlockCode(err); code != "" {
		codes = append(codes, code)
	}
	return codes, problem
}

func stateBlockCode(err error) string {
	var reference *referenceConflictError
	var recovery *RecoveryError
	var record RecordError
	var missing MissingRecord
	var read storeReadError
	switch {
	case errors.As(err, &missing):
		return BlockMissingRecord
	case errors.As(err, &record):
		return record.Kind
	case errors.Is(err, ErrBusy):
		return DetailBusy
	case errors.As(err, &recovery) && recovery.Next == LocateLock:
		return DetailLockError
	case errors.As(err, &reference):
		return BlockVolumeReferenceConflict
	case errors.As(err, &read):
		return StoreFailureCode(err)
	default:
		return ""
	}
}
