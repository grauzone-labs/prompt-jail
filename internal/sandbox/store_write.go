package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
)

// writeRecord publishes a complete record before the first backend call.
// The result reports whether the rename succeeded, even if a later
// directory sync or rollback failed.
func writeRecord(root *os.Root, record Record) (bool, error) {
	if err := record.validate(); err != nil {
		return false, err
	}
	// Only the process holding this name's lock uses its temporary file.
	// Remove an incomplete write left by an interrupted process.
	temporary := ".pending-" + string(record.Name)
	if info, err := root.Lstat(temporary); err == nil {
		if !info.Mode().IsRegular() {
			return false, recoverWith(CheckStateDirectory, errors.New("the temporary record path is not a regular file"))
		}
		if err := root.Remove(temporary); err != nil {
			return false, pathCause(err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, pathCause(err)
	}
	file, err := root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return false, pathCause(err)
	}
	writeErr := json.NewEncoder(file).Encode(storedRecord{
		Name: record.Name, ID: record.ID, Backend: record.Backend, Version: recordVersion,
	})
	if writeErr == nil {
		writeErr = file.Sync()
	}
	writeErr = errors.Join(pathCause(writeErr), pathCause(file.Close()))
	if writeErr == nil {
		writeErr = pathCause(publishRecord(root, temporary, recordFile(record.Name)))
		if errors.Is(writeErr, fs.ErrExist) {
			writeErr = recoverWith(CheckStatus, fmt.Errorf("another record appeared before publication: %w", writeErr))
		}
	}
	if writeErr != nil {
		// After a successful rename the temporary name is no longer ours.
		if err := root.Remove(temporary); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, recoverWith(CheckStateDirectory, fmt.Errorf("%w. Could not clear the temporary record: %w", writeErr, pathCause(err)))
		}
		return false, writeErr
	}
	if err := syncStateDirectory(root); err != nil {
		return true, rollbackUnsyncedRecord(root, record.Name, err)
	}
	return true, nil
}

func rollbackUnsyncedRecord(root *os.Root, name backend.SandboxName, syncErr error) error {
	cause := fmt.Errorf("could not sync the new record: %w. No backend operation was attempted", pathCause(syncErr))
	removal, cleanupErr := removeRecord(root, name)
	if cleanupErr != nil {
		cause = fmt.Errorf("%w. Rollback: %w", cause, cleanupErr)
	} else {
		cause = fmt.Errorf("%w. The new record was removed", cause)
	}
	return &RecoveryError{Next: removal.recoveryStep(CheckStateDirectory), Rollback: removal, cause: cause}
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

// A rename keeps the original labels without leaving an active record or
// reserving the name. The name lock protects both paths across deletion.
func finishDelete(root *os.Root, record Record, saveReference bool) (RecordRemoval, error) {
	if !saveReference {
		return removeRecord(root, record.Name)
	}
	reference := record.VolumeReferenceFile()
	if err := publishRecord(root, recordFile(record.Name), reference); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return RecordNotRemoved, referenceConflict(root, reference)
		}
		return RecordNotRemoved, fmt.Errorf("could not save the volume reference: %w", pathCause(err))
	}
	if err := syncStateDirectory(root); err != nil {
		return RecordRemovalUnsynced, fmt.Errorf("saved the volume reference %q, but syncing the state directory failed: %w. The reference may not survive a crash", reference, pathCause(err))
	}
	return RecordRemoved, nil
}

// removeRecord reports whether the record was unlinked, even if syncing
// its directory fails. A sync error means the removal may not survive a crash.
func removeRecord(root *os.Root, name backend.SandboxName) (RecordRemoval, error) {
	if err := root.Remove(recordFile(name)); err != nil {
		return RecordNotRemoved, fmt.Errorf("could not remove the record of sandbox %q: %w", name, pathCause(err))
	}
	if err := syncStateDirectory(root); err != nil {
		return RecordRemovalUnsynced, fmt.Errorf("removed the record of sandbox %q, but syncing the state directory failed: %w. The removal may not survive a crash", name, pathCause(err))
	}
	return RecordRemoved, nil
}
