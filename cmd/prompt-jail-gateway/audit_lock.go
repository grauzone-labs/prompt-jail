//go:build unix && !aix

package main

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// lockAuditFile takes an exclusive advisory lock until the file closes.
// It fails immediately if another writer holds the lock.
func lockAuditFile(file *os.File) error {
	err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if err != nil {
		return auditLockError(file.Name(), err)
	}
	return nil
}

func auditLockError(path string, err error) error {
	if errors.Is(err, unix.EWOULDBLOCK) {
		return fmt.Errorf("the outbound audit event file %q is already in use: choose a different file for each gateway", path)
	}
	problem := fmt.Errorf("cannot lock the outbound audit event file %q: %w", path, err)
	switch {
	case errors.Is(err, unix.EOPNOTSUPP), errors.Is(err, unix.ENOTSUP):
		return fmt.Errorf("%w: use a filesystem that supports flock", problem)
	case errors.Is(err, unix.ENOLCK):
		return fmt.Errorf("%w: retry later or use a filesystem that supports flock", problem)
	default:
		return problem
	}
}
