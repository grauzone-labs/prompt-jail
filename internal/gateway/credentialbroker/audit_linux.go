package credentialbroker

import (
	"errors"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// OpenAudit opens one gateway's private audit file for append. The writer
// refuses events that would exceed AuditFileLimit and retains existing records.
func OpenAudit(path string, warnings io.Writer) (*AuditFile, error) {
	flags := unix.O_RDWR | unix.O_APPEND | unix.O_CREAT | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
	fd, err := unix.Open(path, flags, 0o600)
	if err != nil {
		switch {
		case errors.Is(err, unix.ELOOP):
			return nil, errors.New("the credential broker audit path must not be a symbolic link")
		case errors.Is(err, os.ErrNotExist):
			return nil, errors.New("the credential broker audit directory does not exist")
		case errors.Is(err, os.ErrPermission), errors.Is(err, unix.EROFS):
			return nil, errors.New("the gateway user needs read and write access to the credential broker audit file and its directory")
		default:
			return nil, errors.New("cannot open the credential broker audit file. Check the file type and available disk space")
		}
	}
	file := os.NewFile(uintptr(fd), path)
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		file.Close()
		return nil, errors.New("the credential broker audit file must be a private regular file (mode 0600)")
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		file.Close()
		return nil, errors.New("cannot lock the credential broker audit file. Check whether another gateway is using it")
	}
	info, err = file.Stat()
	if err != nil {
		file.Close()
		return nil, errAuditUnreadable
	}
	audit := &AuditFile{
		file:     file,
		path:     path,
		warnings: warnings,
		usage:    newAuditUsage(),
	}
	if info.Size() > AuditFileLimit || audit.readUsage() != nil {
		audit.problem = errAuditUnreadable
	} else if err := syncAuditDirectory(path); err != nil {
		audit.directorySyncPending = true
	}
	if warnings != nil {
		status := audit.status()
		status.WriteWarnings(warnings)
		audit.warned = auditFaults{audit.problem, status.Moved, audit.directorySyncPending}
	}
	return audit, nil
}

func rotateAuditFile(current *os.File, path string, summary []byte) (_ *os.File, _ string, rotationErr error) {
	defer func() {
		if errors.Is(rotationErr, os.ErrPermission) || errors.Is(rotationErr, unix.EROFS) {
			rotationErr = errAuditDirectoryReadOnly
		}
	}()
	_, pathErr := os.Lstat(path)
	missing := errors.Is(pathErr, os.ErrNotExist)
	if !missing && !auditPathMatches(current, path) {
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

	// Prepare the summary before publishing either name. If writing fails,
	// the active file and its in-memory counters are still authoritative.
	if len(summary) != 0 {
		if _, err := next.Write(summary); err != nil {
			return nil, "", err
		}
	}
	if err := next.Sync(); err != nil {
		return nil, "", err
	}

	// Keep the old contents at the archive path before replacing the
	// active path. An existing archive must be collected or moved first.
	archive := path + ".previous"
	if missing {
		err = recoverArchive(current, archive)
	} else {
		err = os.Link(path, archive)
	}
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			err = errAuditArchiveExists
		}
		return nil, "", err
	}
	if err := dir.Sync(); err != nil {
		return nil, "", errors.Join(err, os.Remove(archive))
	}
	if missing {
		// Never replace a file that appeared during recovery.
		err = unix.Renameat2(unix.AT_FDCWD, next.Name(), unix.AT_FDCWD, path, unix.RENAME_NOREPLACE)
		if errors.Is(err, os.ErrExist) {
			err = errAuditMoved
		}
	} else if !auditPathMatches(current, path) {
		err = errAuditMoved
	} else {
		err = os.Rename(next.Name(), path)
	}
	if err != nil {
		return nil, "", errors.Join(err, os.Remove(archive))
	}
	installed = true
	// Adopt the new inode even when the rename could not be made durable.
	return next, archive, dir.Sync()
}

// recoverArchive copies the still-open file after an unlink or move. Publish
// only a complete private copy, without overwriting an earlier archive.
func recoverArchive(current *os.File, archive string) error {
	info, err := current.Stat()
	if err != nil {
		return err
	}
	if info.Size() > AuditFileLimit {
		return errAuditUnreadable
	}
	saved, err := os.CreateTemp(filepath.Dir(archive), ".broker-recovery-*")
	if err != nil {
		return err
	}
	defer os.Remove(saved.Name())
	defer saved.Close()
	if _, err := io.CopyN(saved, io.NewSectionReader(current, 0, info.Size()), info.Size()); err != nil {
		return err
	}
	if err := saved.Sync(); err != nil {
		return err
	}
	return os.Link(saved.Name(), archive)
}
