package credentialbroker

import (
	"errors"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// OpenAudit opens one gateway's private audit file for append. The writer
// refuses events that would exceed AuditFileLimit without discarding history.
func OpenAudit(path string, warnings io.Writer) (*AuditFile, error) {
	flags := unix.O_RDWR | unix.O_APPEND | unix.O_CREAT | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
	fd, err := unix.Open(path, flags, 0o600)
	if err != nil {
		return nil, errors.New("cannot open the credential broker audit file")
	}
	file := os.NewFile(uintptr(fd), path)
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		file.Close()
		return nil, errors.New("the credential broker audit file must be a private regular file (mode 0600)")
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		file.Close()
		return nil, errors.New("cannot lock the credential broker audit file")
	}
	info, err = file.Stat()
	if err != nil {
		file.Close()
		return nil, errAuditUnreadable
	}
	audit := &AuditFile{
		file:        file,
		path:        path,
		warnings:    warnings,
		credential:  auditAllowance{name: credentialUse, AuditAllowanceStatus: AuditAllowanceStatus{Limit: AuditCredentialUseLimit}},
		destination: auditAllowance{name: destinationRefusals, AuditAllowanceStatus: AuditAllowanceStatus{Limit: AuditDestinationRefusalLimit}},
		other:       auditAllowance{name: otherRefusals, AuditAllowanceStatus: AuditAllowanceStatus{Limit: AuditOtherRefusalLimit}},
	}
	if info.Size() > AuditFileLimit || audit.readUsage() != nil {
		audit.problem = errAuditUnreadable
	} else if err := syncAuditDirectory(path); err != nil {
		audit.problem = errAuditSyncFailed
	}
	return audit, nil
}

func syncAuditDirectory(path string) error {
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func rotateAuditFile(current *os.File, path string) (_ *os.File, _ string, rotationErr error) {
	defer func() {
		if errors.Is(rotationErr, os.ErrPermission) || errors.Is(rotationErr, unix.EROFS) {
			rotationErr = errAuditDirectoryReadOnly
		}
	}()
	if !auditPathMatches(current, path) {
		return nil, "", errAuditMoved
	}
	if err := current.Sync(); err != nil {
		return nil, "", err
	}

	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return nil, "", err
	}
	defer dir.Close()
	next, err := os.CreateTemp(dir.Name(), ".broker-audit-*")
	if err != nil {
		return nil, "", err
	}
	installed := false
	defer func() {
		if !installed {
			next.Close()
			os.Remove(next.Name())
		}
	}()
	flags, err := unix.FcntlInt(next.Fd(), unix.F_GETFL, 0)
	if err != nil {
		return nil, "", err
	}
	if _, err := unix.FcntlInt(next.Fd(), unix.F_SETFL, flags|unix.O_APPEND); err != nil {
		return nil, "", err
	}
	if err := unix.Flock(int(next.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return nil, "", err
	}

	// Keep the old contents at the archive path before replacing the
	// active path. An existing archive must be collected or moved first.
	archive := path + ".previous"
	if err := os.Link(path, archive); err != nil {
		if errors.Is(err, os.ErrExist) {
			err = errAuditArchiveExists
		}
		return nil, "", err
	}
	if err := dir.Sync(); err != nil {
		return nil, "", errors.Join(err, os.Remove(archive))
	}
	if err := os.Rename(next.Name(), path); err != nil {
		return nil, "", errors.Join(err, os.Remove(archive))
	}
	installed = true
	// Adopt the new inode even when the rename could not be made durable.
	return next, archive, dir.Sync()
}
