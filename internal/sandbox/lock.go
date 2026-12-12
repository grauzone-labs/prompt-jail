package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"runtime"
	"time"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
)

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

// withLockCheck consults checkAdapter only if the lock is busy or fails.
// This can explain why waiting is pointless, but never authorize a change.
func withLockCheck(ctx context.Context, dir string, name backend.SandboxName, checkAdapter, action func(*os.Root) error) error {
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
	diagnose := func() error {
		if checkAdapter == nil {
			return nil
		}
		return checkAdapter(root)
	}
	lock, err := openLock(root, true)
	if err != nil {
		return changeBlockers(diagnose(), recoverWith(LocateLock, err))
	}
	defer lock.Close()
	wait, cancel := context.WithTimeout(ctx, LockTimeout)
	defer cancel()
	err = lockFile(wait, lock, name, diagnose)
	if cause := ctx.Err(); cause != nil {
		return fmt.Errorf("the command ended before changing a sandbox or its record: %w", operationFailure(ctx, cause))
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf(busyLockMessage+" (%d-second lock limit). Retry after the other command finishes", name, ErrBusy, LockTimeout/time.Second)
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
		if existing.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("the state store lock .lock is a symbolic link. Leave .lock in place. Check the state directory yourself or ask your local system administrator")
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
		// Owner and ACL checks can fail at the OS boundary. Only expose
		// policy diagnostics, never the underlying system error.
		if isSystemError(err) {
			return lockError{err}
		}
		return fmt.Errorf("unsafe .lock file: %w", err)
	}
	return nil
}

// ErrBusy means another command holds the lock for this sandbox name.
var ErrBusy = errors.New("busy")

const busyLockMessage = "the lock for sandbox %q is %w"

// A nonblocking check may report another blocker alongside the lock.
func lockBusy(name backend.SandboxName) error {
	return fmt.Errorf(busyLockMessage+". Wait for the other command to finish", name, ErrBusy)
}

// A preview never holds the shared lock across a confirmation prompt.
func checkIdle(root *os.Root, name backend.SandboxName) error {
	probe := lockProbe{root: root}
	defer probe.close()
	return probe.acquire(name)
}

// A listing reuses one read-only handle. Only the current record's byte
// is locked, and only while reading that record.
type lockProbe struct {
	root *os.Root
	file *os.File
}

func (p *lockProbe) close() {
	if p.file != nil {
		p.file.Close()
		p.file = nil
	}
}

// acquire never waits or creates a file. A nil file with no error means
// there is no writer yet or the operating system does not support changes.
func (p *lockProbe) acquire(name backend.SandboxName) error {
	if checkChangeSupport() != nil {
		return nil
	}
	if p.file == nil {
		file, err := openLock(p.root, false)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return recoverWith(LocateLock, err)
		}
		p.file = file
	} else if err := verifyLock(p.root, p.file); err != nil {
		// Skip this check and open the current lock afresh for the next row.
		p.close()
		return recoverWith(LocateLock, err)
	}
	available, err := tryLock(p.file, lockOffset(name), false)
	if err != nil {
		return recoverWith(LocateLock, lockError{err})
	}
	if !available {
		return lockBusy(name)
	}
	return nil
}

func (p *lockProbe) release(name backend.SandboxName) error {
	if err := unlockByte(p.file, lockOffset(name)); err != nil {
		// Closing also releases any lock that might still be held.
		p.close()
		return recoverWith(LocateLock, lockError{err})
	}
	return nil
}

func lockFile(ctx context.Context, file *os.File, name backend.SandboxName, diagnose func() error) error {
	offset := lockOffset(name)
	var blocker error
	for first := true; ctx.Err() == nil; first = false {
		locked, err := tryLock(file, offset, true)
		if err != nil {
			return changeBlockers(diagnose(), recoverWith(LocateLock, lockError{err}))
		}
		if locked {
			return nil
		}
		if blocker != nil {
			return changeBlockers(blocker, lockBusy(name))
		}
		if first {
			blocker = diagnose()
			// Try again before returning a diagnosis based on an unlocked
			// snapshot. A writer may have finished during the check.
			if blocker != nil {
				continue
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(25 * time.Millisecond):
		}
	}
	return ctx.Err()
}
