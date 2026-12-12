// Package sandbox manages sandbox records on the workstation and coordinates
// lifecycle operations with the backend named in each record.
package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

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
		return "", storeReadError{fmt.Errorf("cannot locate the state store: %w. Set %s to an absolute path", err, variable)}
	}
	if !filepath.IsAbs(home) {
		return "", storeReadError{fmt.Errorf("cannot locate the state store: the home directory must be an absolute path. Set %s to an absolute path", variable)}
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

// Include the final period when deciding whether to quote a mismatched name.
const maxNameMismatchBytes = 80

// RecordError lets scripts identify a skipped record without parsing advice.
type RecordError struct {
	Path       string `json:"path"`
	Kind       string `json:"kind"`
	Message    string `json:"message"`
	cause      error
	releaseErr error
	reference  bool
}

func (e RecordError) Unwrap() error { return e.cause }

type unsafeStateFile struct{ cause error }

// Show the policy violation when known, but keep failed OS checks private.
func (e unsafeStateFile) Error() string {
	if isSystemError(e.cause) {
		return "could not verify file safety. Check ownership, permissions and hard links"
	}
	return e.cause.Error()
}

func isSystemError(err error) bool {
	var errno syscall.Errno
	var pathErr *fs.PathError
	return errors.As(err, &errno) || errors.As(err, &pathErr)
}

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
		return problem(RecordDamaged, err.Error(), err)
	}
	data, err := readRecordFile(root, fileName)
	if err != nil {
		var pathErr *fs.PathError
		var unsafe unsafeStateFile
		switch {
		case errors.As(err, &unsafe):
			return problem(RecordUnsafe, unsafe.Error(), err)
		case errors.Is(err, errRecordChanged):
			return problem(RecordChanged, "Run the command again", err)
		case errors.Is(err, fs.ErrPermission):
			reason := fs.ErrPermission.Error()
			if errors.As(err, &pathErr) {
				reason = pathErr.Err.Error()
			}
			return problem(RecordPermissionDenied, reason+". Check that your account can read this file and enter its parent directories", err)
		case errors.As(err, &pathErr):
			return problem(RecordReadError, "Check the file and storage device before retrying", err)
		default:
			return problem(RecordDamaged, err.Error(), err)
		}
	}
	var record storedRecord
	if err := json.Unmarshal(data, &record); err != nil {
		var wrongType *json.UnmarshalTypeError
		if errors.As(err, &wrongType) {
			switch wrongType.Field {
			case "name", "id", "backend":
				return problem(RecordDamaged, fmt.Sprintf("field %q must be a string", wrongType.Field), err)
			case "schema_version":
				return problem(RecordDamaged, `field "schema_version" must be an integer`, err)
			default:
				return problem(RecordDamaged, subject+" must be a JSON object", err)
			}
		}
		return problem(RecordDamaged, subject+" is not valid JSON", err)
	}
	if record.Version <= 0 {
		return problem(RecordDamaged, "the schema version is missing or invalid. Required fields are schema_version, name, id and backend", nil)
	}
	if record.Version != recordVersion {
		return problem(RecordUnsupportedVersion, fmt.Sprintf("unsupported schema version %d", record.Version), nil)
	}
	// A damaged field can occupy almost the entire file. Keep the path
	// and field in the diagnostic without copying a large value into it.
	if record.Name != name {
		message := fmt.Sprintf("the stored name %q does not match the filename for %q", record.Name, name)
		if len(message)+1 > maxNameMismatchBytes {
			message = "the stored name does not match the filename"
		}
		return problem(RecordDamaged, message, nil)
	}
	if record.ID == "" {
		return problem(RecordDamaged, "the sandbox identifier (id) is missing", nil)
	}
	result := Record{Name: record.Name, ID: record.ID, Backend: record.Backend}
	if err := result.validate(); err != nil {
		// The name already matched the validated filename.
		if errors.Is(err, backend.ErrInvalidID) {
			return problem(RecordDamaged, "the sandbox identifier (id) is invalid", err)
		}
		return problem(RecordDamaged, "the backend name is missing or invalid", err)
	}
	if reference && fileName != result.VolumeReferenceFile() {
		return problem(RecordDamaged, "the saved label values do not match the volume reference filename", nil)
	}
	return result, nil
}

func readRecordFile(root *os.Root, name string) ([]byte, error) {
	before, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, unsafeStateFile{errors.New(nonRegularFileMessage(before.Mode()))}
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

// Only failures to locate or read the store should produce store codes
// in previews. Invalid inputs and unrelated OS errors have no such code.
type storeReadError struct{ error }

func (e storeReadError) Unwrap() error { return e.error }

type directoryRejected struct{ cause error }

func (e directoryRejected) Error() string { return e.cause.Error() }
func (e directoryRejected) Unwrap() error { return e.cause }

// StoreFailureCode gives listings and previews the same diagnosis for a
// failed store check. A permission error means access could not be verified.
func StoreFailureCode(err error) string {
	var rejected directoryRejected
	if errors.As(err, &rejected) && !errors.Is(err, fs.ErrPermission) {
		return StoreUnsafe
	}
	return StoreUnreadable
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

// Keep the cause without repeating the filesystem operation and path.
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
		return nil, fmt.Errorf("cannot use state directory %q: %w", dir, directoryRejected{pathCause(err)})
	}
	return root, nil
}

type recordScan struct {
	records         []Record
	problems        []RecordError
	hasRecordBackup bool
}

func scanRecords(ctx context.Context, root *os.Root, prefix string) (recordScan, error) {
	var scan recordScan
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return scan, fmt.Errorf("read state directory %q: %w. Check that your account can list this directory", root.Name(), pathCause(err))
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return scan, err
		}
		name, match := strings.CutPrefix(entry.Name(), prefix)
		if !match {
			continue
		}
		if prefix == recordPrefix && strings.HasSuffix(name, recordSuffix+".backup") {
			// A backup is only a filename hint. Never open it as a record.
			scan.hasRecordBackup = true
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
			scan.problems = append(scan.problems, *err)
			continue
		}
		scan.records = append(scan.records, record)
	}
	return scan, nil
}

func hardLinkError(file *os.File) error {
	if filepath.Base(file.Name()) == ".lock" {
		return errors.New("the lock has another hard link. Leave .lock in place. Let all commands finish, then check the link count yourself or ask your local system administrator")
	}
	return errors.New("this file has another hard link. Compare it with a trusted backup and restore a separate file with only one link. " + noBackupAdvice)
}
