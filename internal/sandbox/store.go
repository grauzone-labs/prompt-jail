// Package sandbox manages sandbox records on the workstation and coordinates
// lifecycle operations with the backend named in each record.
package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
)

// Record is the workstation's record of one sandbox. Its name is used on
// the command line and its identifier is used in calls to the backend.
type Record struct {
	Name    backend.SandboxName `json:"name"`
	ID      backend.ID          `json:"id,omitempty"`
	Backend string              `json:"backend,omitempty"`
}

// validate checks the fields that a record carries to the backend.
func (r Record) validate() error {
	if err := r.Name.Validate(); err != nil {
		return err
	}
	if err := r.ID.Validate(); err != nil {
		return err
	}
	return backend.ValidateBackendName(r.Backend)
}

// StateHomeVariable names the setting for the state directory's base path.
func StateHomeVariable() string {
	if runtime.GOOS == "windows" {
		return "LOCALAPPDATA"
	}
	return "XDG_STATE_HOME"
}

// StateDir locates the records on the workstation without touching the disk.
func StateDir() (string, error) {
	variable := StateHomeVariable()
	if base := os.Getenv(variable); filepath.IsAbs(base) {
		return filepath.Join(base, "prompt-jail", "sandboxes"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot locate the state store: %w. Set %s to an absolute path", err, variable)
	}
	if !filepath.IsAbs(home) {
		return "", fmt.Errorf("cannot locate the state store: the home directory must be an absolute path. Set %s to an absolute path", variable)
	}
	if runtime.GOOS == "windows" {
		return filepath.Join(home, "AppData", "Local", "prompt-jail", "sandboxes"), nil
	}
	return filepath.Join(home, ".local", "state", "prompt-jail", "sandboxes"), nil
}

const recordPrefix = "sandbox-"
const recordSuffix = ".json"
const referencePrefix = "volume-reference."

func recordFile(name backend.SandboxName) string { return recordPrefix + string(name) + recordSuffix }

const recordVersion = 1

// storedRecord defines the file format independently of CLI results.
type storedRecord struct {
	Name    backend.SandboxName `json:"name"`
	ID      backend.ID          `json:"id"`
	Backend string              `json:"backend"`
	Version int                 `json:"schema_version"`
}

// Records contain three short names and a version. Leave room for future
// fields but bound the bytes read even when the file grows during a read.
const maxRecordBytes = 64 << 10

const (
	restoreRecord     = "Restore an intact record from a trusted backup."
	checkBeforeMoving = "Otherwise, check the backend for the sandbox and its volumes. If you cannot verify the sandbox is gone, leave the file in place. If it is gone, move the damaged record to a safe place outside the state directory."
)

// RecordError lets scripts identify a skipped record without parsing advice.
type RecordError struct {
	Path      string `json:"path"`
	Kind      string `json:"kind"`
	Message   string `json:"message"`
	cause     error
	reference bool
}

const (
	damaged            = "damaged"
	unsupportedVersion = "unsupported_version"
	permissionDenied   = "permission_denied"
	unsafeFile         = "unsafe_file"
	changed            = "changed"
	readFailure        = "read_error"
)

// Label is the short description used in listings and operation failures.
func (e RecordError) Label() string {
	label := "Read error"
	switch e.Kind {
	case damaged:
		if e.reference {
			return "Damaged volume reference"
		}
		label = "Damaged record"
	case unsupportedVersion:
		label = "Unsupported version"
	case unsafeFile:
		label = "Unsafe file"
	case permissionDenied:
		if e.reference {
			return "Cannot read volume reference"
		}
		label = "Cannot read record"
	case changed:
		if e.reference {
			return "Volume reference changed"
		}
		label = "Record changed"
	}
	return label
}

func (e RecordError) Error() string {
	return fmt.Sprintf("%s: %q: %s", e.Label(), e.Path, e.Message)
}

// RepairSteps applies to damaged active records only.
func (e RecordError) RepairSteps() []string {
	if e.Kind != damaged {
		return nil
	}
	return []string{
		"Let any changes in progress finish first.",
		restoreRecord,
		checkBeforeMoving,
		"Keep the original file even if you cannot read its labels. Moving it creates no volume reference.",
	}
}

func (e RecordError) Unwrap() error { return e.cause }

type unsafeStateFile struct{ error }

var errRecordChanged = errors.New("the record changed while it was being opened")

// readRecord checks the record against its filename before using its contents.
func readRecord(root *os.Root, name backend.SandboxName) (Record, *RecordError) {
	return readStoredRecord(root, recordFile(name), name)
}

func readStoredRecord(root *os.Root, fileName string, name backend.SandboxName) (Record, *RecordError) {
	path := filepath.Join(root.Name(), fileName)
	reference := strings.HasPrefix(fileName, referencePrefix)
	subject := "the record"
	if reference {
		subject = "the volume reference"
	}
	problem := func(kind, message string, cause error) (Record, *RecordError) {
		return Record{}, &RecordError{Path: path, Kind: kind, Message: message, cause: cause, reference: reference}
	}
	if err := name.Validate(); err != nil {
		return problem(damaged, err.Error(), err)
	}
	data, err := readRecordFile(root, fileName)
	if err != nil {
		var pathErr *fs.PathError
		var unsafe unsafeStateFile
		switch {
		case errors.As(err, &unsafe):
			return problem(unsafeFile, unsafe.Error(), err)
		case errors.Is(err, errRecordChanged):
			return problem(changed, "Run the command again", err)
		case errors.Is(err, fs.ErrPermission):
			reason := fs.ErrPermission.Error()
			if errors.As(err, &pathErr) {
				reason = pathErr.Err.Error()
			}
			return problem(permissionDenied, reason+". Check that your account can read this file and enter its parent directories", err)
		case errors.As(err, &pathErr):
			return problem(readFailure, "Check the file and storage device before retrying", err)
		default:
			return problem(damaged, err.Error(), err)
		}
	}
	var record storedRecord
	if err := json.Unmarshal(data, &record); err != nil {
		var wrongType *json.UnmarshalTypeError
		if errors.As(err, &wrongType) {
			switch wrongType.Field {
			case "name", "id", "backend":
				return problem(damaged, fmt.Sprintf("field %q must be a string", wrongType.Field), err)
			case "schema_version":
				return problem(damaged, `field "schema_version" must be an integer`, err)
			default:
				return problem(damaged, subject+" must be a JSON object", err)
			}
		}
		return problem(damaged, subject+" is not valid JSON", err)
	}
	if record.Version <= 0 {
		return problem(damaged, "the schema version is missing or invalid", nil)
	}
	if record.Version != recordVersion {
		return problem(unsupportedVersion, fmt.Sprintf("unsupported schema version %d. Use a build that supports that version", record.Version), nil)
	}
	if record.Name != name {
		return problem(damaged, fmt.Sprintf("the stored name %q does not match the filename for %q", record.Name, name), nil)
	}
	result := Record{Name: record.Name, ID: record.ID, Backend: record.Backend}
	if err := result.validate(); err != nil {
		return problem(damaged, err.Error(), err)
	}
	if reference && fileName != result.VolumeReferenceFile() {
		return problem(damaged, "the saved labels do not match the volume reference filename", nil)
	}
	return result, nil
}

func readRecordFile(root *os.Root, name string) ([]byte, error) {
	before, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, errors.New("this path must be a regular file")
	}
	return readInspectedRecord(root, name, before)
}

// A lock-free list may race a replacement. Check the opened file itself
// before reading, and never wait for a FIFO writer on Unix.
func readInspectedRecord(root *os.Root, name string, before fs.FileInfo) ([]byte, error) {
	file, err := root.OpenFile(name, os.O_RDONLY|recordOpenFlags, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || !os.SameFile(before, info) {
		return nil, errRecordChanged
	}
	if err := verifyStateFile(file, info); err != nil {
		return nil, unsafeStateFile{err}
	}
	data, err := io.ReadAll(io.LimitReader(file, maxRecordBytes+1))
	if len(data) > maxRecordBytes {
		return nil, fmt.Errorf("record exceeds %d bytes", maxRecordBytes)
	}
	return data, err
}

type directoryRejected struct{ cause error }

func (e directoryRejected) Error() string { return e.cause.Error() }
func (e directoryRejected) Unwrap() error { return e.cause }

// IsUnsafeDirectory distinguishes a rejected store from an unreadable one.
func IsUnsafeDirectory(err error) bool {
	var rejected directoryRejected
	return errors.As(err, &rejected) && !errors.Is(err, fs.ErrPermission)
}

// Compare the checked path with the open handle used for records, even
// if a parent was renamed while the store's permissions were checked.
func verifyDirectoryIdentity(path string, opened os.FileInfo) error {
	current, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !os.SameFile(opened, current) {
		return errors.New("the state directory changed during verification. Retry after other changes finish")
	}
	return nil
}

// The caller names the path once and supplies the recovery advice.
func pathCause(err error) error {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Err
	}
	return err
}

// directoryAccessAdvice applies whether the store or one of its parents blocked access.
const directoryAccessAdvice = "Check that your account can read and enter this directory. Check access to its parent directories too."

// openStateRoot verifies the leaf directory before any record is read or written.
func openStateRoot(dir string) (*os.Root, error) {
	// Opening a pipe as a directory can block before OpenRoot checks its type.
	if info, err := os.Stat(dir); err == nil && !info.IsDir() {
		return nil, fmt.Errorf("the state path %q is not a directory. Check that the state path and its parents are directories", dir)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return nil, fmt.Errorf("the state directory could not be opened: %q: %w. %s", dir, fs.ErrPermission, directoryAccessAdvice)
		}
		return nil, fmt.Errorf("the state directory could not be opened: %q: %w. Check that the state path and its parents are directories", dir, pathCause(err))
	}
	if err := verifyStateDirectory(root); err != nil {
		root.Close()
		var rejected directoryRejected
		if errors.As(err, &rejected) {
			return nil, err
		}
		return nil, fmt.Errorf("cannot use state directory %q: %w", dir, directoryRejected{err})
	}
	return root, nil
}

// VolumeReferences reads only the saved labels of deleted sandboxes.
// It neither contacts an adapter nor asserts that any volumes still exist.
func (l Lifecycle) VolumeReferences(ctx context.Context) ([]Record, []RecordError, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	root, err := openStateRoot(l.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	return scanRecords(ctx, root, referencePrefix)
}

func scanRecords(ctx context.Context, root *os.Root, prefix string) (records []Record, recordErrors []RecordError, err error) {
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, nil, fmt.Errorf("read state directory %q: %w. Check that your account can list this directory", root.Name(), pathCause(err))
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return records, recordErrors, err
		}
		name, match := strings.CutPrefix(entry.Name(), prefix)
		if !match {
			continue
		}
		name, match = strings.CutSuffix(name, recordSuffix)
		if !match {
			continue
		}
		if prefix == referencePrefix {
			name, _, _ = strings.Cut(name, ".")
		}
		record, err := readStoredRecord(root, entry.Name(), backend.SandboxName(name))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue // a concurrent delete removed this record
			}
			recordErrors = append(recordErrors, *err)
			continue
		}
		records = append(records, record)
	}
	return records, recordErrors, nil
}

func checkChangeSupport() error {
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		return errors.New("the state store supports lifecycle changes on Linux and Windows")
	}
	return nil
}

// withLock serializes changes to one name across CLI processes. Lock a
// single byte beyond EOF in the same empty file for every name. A collision
// only makes two unrelated names wait. The OS releases the lock on close.
func withLock(ctx context.Context, dir string, name backend.SandboxName, action func(*os.Root) error) error {
	return withLockCheck(ctx, dir, name, nil, action)
}

// withLockCheck consults beforeWait only on contention. That check can
// explain why waiting is pointless, but can never authorize a change.
func withLockCheck(ctx context.Context, dir string, name backend.SandboxName, beforeWait, action func(*os.Root) error) error {
	if err := name.Validate(); err != nil {
		return err
	}
	if err := checkChangeSupport(); err != nil {
		return err
	}
	root, err := openStateRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	lock, err := openLock(root, true)
	if err != nil {
		return recoverWith(LocateLock, err)
	}
	defer lock.Close()
	wait, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err = lockFile(wait, lock, lockOffset(name), root, beforeWait)
	if cause := ctx.Err(); cause != nil {
		return fmt.Errorf("the command ended before changing a sandbox or its record: %w", operationError{cause})
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return lockBusy(name, " (10-second lock limit)")
	}
	if err != nil {
		return err
	}
	return action(root)
}

func lockOffset(name backend.SandboxName) int64 {
	// Use the same non-negative, signed offset on Linux and Windows.
	sum := sha256.Sum256([]byte(name))
	return int64(binary.BigEndian.Uint64(sum[:]) >> 2)
}

// Keep system errors for errors.Is without printing a path or system call.
type lockError struct{ cause error }

func (e lockError) Unwrap() error { return e.cause }

func (e lockError) Error() string {
	if errors.Is(e.cause, fs.ErrPermission) {
		return "permission denied for the state store lock .lock. Check that your account can read and write it and enter its parent directories"
	}
	return "cannot access the state store lock .lock. Check the state directory permissions and filesystem support for byte-range locks"
}

// openLock never creates a file for a reader. Exclusive creation on the
// write path cannot follow a dangling link and create its target.
func openLock(root *os.Root, write bool) (*os.File, error) {
	var lock *os.File
	var err error
	mode := os.O_RDONLY
	if write {
		mode = os.O_RDWR
		lock, err = root.OpenFile(".lock", os.O_CREATE|os.O_EXCL|mode, 0600)
	}
	if !write || errors.Is(err, fs.ErrExist) {
		existing, statErr := root.Lstat(".lock")
		if statErr != nil {
			return nil, lockError{statErr}
		}
		if !existing.Mode().IsRegular() {
			return nil, errors.New("the state store lock .lock must be a regular file")
		}
		lock, err = root.OpenFile(".lock", mode|recordOpenFlags, 0)
	}
	if err != nil {
		return nil, lockError{err}
	}
	if err := verifyLock(root, lock); err != nil {
		lock.Close()
		return nil, err
	}
	return lock, nil
}

func verifyLock(root *os.Root, lock *os.File) error {
	info, err := lock.Stat()
	if err != nil {
		return lockError{err}
	}
	pathInfo, err := root.Lstat(".lock")
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(info, pathInfo) {
		return errors.New("the state store lock .lock changed or is a symbolic link. Check the state directory before retrying")
	}
	if err := verifyStateFile(lock, info); err != nil {
		return fmt.Errorf("unsafe state store lock .lock: %w", err)
	}
	return nil
}

var errBusy = errors.New("busy")

func lockBusy(name backend.SandboxName, limit string) error {
	return fmt.Errorf("the lock for sandbox %q is %w%s. Retry after the other command finishes", name, errBusy, limit)
}

// Probe after reading the record. Create publishes its record under an
// exclusive lock before the backend knows the identifier. A shared probe
// never waits, does not exclude other readers and ends before any prompt.
func checkIdle(root *os.Root, name backend.SandboxName) error {
	if checkChangeSupport() != nil {
		return nil
	}
	lock, err := openLock(root, false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil // No writer has created the store lock yet.
	}
	if err != nil {
		return recoverWith(LocateLock, err)
	}
	defer lock.Close()
	available, err := tryLock(lock, lockOffset(name), false)
	if err != nil {
		return recoverWith(LocateLock, lockError{err})
	}
	if !available {
		return lockBusy(name, "")
	}
	return nil
}

func lockFile(ctx context.Context, file *os.File, offset int64, root *os.Root, beforeWait func(*os.Root) error) error {
	var blocker error
	for ctx.Err() == nil {
		locked, err := tryLock(file, offset, true)
		if err != nil {
			return recoverWith(LocateLock, lockError{err})
		}
		if locked {
			return nil
		}
		if blocker != nil {
			return blocker
		}
		if beforeWait != nil {
			blocker = beforeWait(root)
			beforeWait = nil
			// A writer may have finished during the check. Try the lock
			// again before returning a diagnosis based on its snapshot.
			continue
		}
		select {
		case <-ctx.Done():
		case <-time.After(25 * time.Millisecond):
		}
	}
	return ctx.Err()
}

// writeRecord publishes a complete record before the first backend call.
// Readers see either the entire record or no record.
func writeRecord(root *os.Root, record Record) error {
	if err := record.validate(); err != nil {
		return err
	}
	// Only the process holding this name's lock uses its temporary file.
	// Remove an incomplete write left by an interrupted process.
	temporary := ".pending-" + string(record.Name)
	if err := root.Remove(temporary); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	file, err := root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(temporary)
	writeErr := json.NewEncoder(file).Encode(storedRecord{
		Name: record.Name, ID: record.ID, Backend: record.Backend, Version: recordVersion,
	})
	if writeErr == nil {
		writeErr = file.Sync()
	}
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	if err := publishRecord(root, temporary, recordFile(record.Name)); err != nil {
		return err
	}
	if err := syncStateDirectory(root); err != nil {
		_, cleanupErr := removeRecord(root, record.Name)
		return errors.Join(fmt.Errorf("sync the new record for sandbox %q: %w", record.Name, err), cleanupErr)
	}
	return nil
}

// publishRecord atomically moves a file within the open store. A writer
// outside prompt-jail can create the destination even while we hold the
// name lock. The operating system must refuse replacement at rename time.
func publishRecord(root *os.Root, source, destination string) error {
	// The native rename calls take paths relative to a directory handle.
	// Restrict both to a single component so they stay inside the root.
	for _, name := range []string{source, destination} {
		if !filepath.IsLocal(name) || name == "." || filepath.Base(name) != name {
			return fs.ErrInvalid
		}
	}
	return renameNoReplace(root, source, destination)
}

// VolumeReferenceFile names the inactive record saved by a default delete.
// The components are validated, contain no dots and include the identifier,
// so a later sandbox with the same name gets a separate reference.
func (r Record) VolumeReferenceFile() string {
	return fmt.Sprintf("%s%s.%s.%s%s", referencePrefix, r.Name, r.Backend, r.ID, recordSuffix)
}

func checkVolumeReferenceFree(root *os.Root, record Record) error {
	reference := record.VolumeReferenceFile()
	if _, err := root.Lstat(reference); err == nil {
		return referenceConflict(root, reference)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func referenceConflict(root *os.Root, reference string) error {
	return fmt.Errorf("cannot save volume reference %q: %w. Verify the existing volume reference and move it to a safe location outside the state directory first", filepath.Join(root.Name(), reference), fs.ErrExist)
}

// A rename keeps the original labels without leaving an active record or
// reserving the name. The name lock protects both paths across deletion.
func finishDelete(root *os.Root, record Record, saveReference bool) (bool, error) {
	if !saveReference {
		return removeRecord(root, record.Name)
	}
	reference := record.VolumeReferenceFile()
	if err := publishRecord(root, recordFile(record.Name), reference); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return false, referenceConflict(root, reference)
		}
		return false, fmt.Errorf("could not save the volume reference: %w", err)
	}
	if err := syncStateDirectory(root); err != nil {
		return true, fmt.Errorf("saved the volume reference %q. Syncing the state directory failed: %w", reference, err)
	}
	return true, nil
}

// removeRecord reports whether the record was unlinked, even if syncing
// its directory fails. A sync error means the removal may not survive a crash.
func removeRecord(root *os.Root, name backend.SandboxName) (bool, error) {
	if err := root.Remove(recordFile(name)); err != nil {
		return false, fmt.Errorf("remove the record of sandbox %q: %w", name, err)
	}
	if err := syncStateDirectory(root); err != nil {
		return true, fmt.Errorf("removed the record of sandbox %q. Syncing the state directory failed: %w", name, err)
	}
	return true, nil
}
