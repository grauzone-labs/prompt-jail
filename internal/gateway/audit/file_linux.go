package audit

import (
	"errors"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// Open locks a private regular file for append. A crash between linking
// the archive and installing the next file leaves two names for one inode.
// Drop only that redundant link before accepting another write.
func Open(path string) (*os.File, error) {
	flags := unix.O_RDWR | unix.O_APPEND | unix.O_CREAT | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
	fd, err := unix.Open(path, flags, 0o600)
	if err != nil {
		switch {
		case errors.Is(err, unix.ELOOP):
			return nil, errors.New("the audit path must not be a symbolic link")
		case errors.Is(err, os.ErrNotExist):
			return nil, errors.New("the audit directory does not exist")
		case errors.Is(err, os.ErrPermission), errors.Is(err, unix.EROFS):
			return nil, errors.New("the gateway user needs read and write access to the audit file and its directory")
		default:
			return nil, errors.New("cannot open the audit file. Check the file type and available disk space")
		}
	}
	file := os.NewFile(uintptr(fd), path)
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		file.Close()
		return nil, errors.New("the audit file must be a private regular file (mode 0600)")
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		file.Close()
		return nil, errors.New("cannot lock the audit file. Check whether another gateway is using it")
	}
	archive := ArchivePath(path)
	previous, err := os.Lstat(archive)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		file.Close()
		return nil, errors.New("cannot check the previous audit file")
	case os.SameFile(info, previous):
		if !Matches(file, path) || os.Remove(archive) != nil || SyncDirectory(path) != nil {
			file.Close()
			return nil, errors.New("cannot recover an interrupted audit rotation. Check the audit directory permissions and disk")
		}
	}
	return file, nil
}

// Rotate preserves current as an archive and installs a locked append-only
// file containing initial. A non-nil file means the switch has happened,
// even if the final directory sync failed. The caller must then adopt it
// and retry the sync before appending.
func Rotate(current *os.File, path string, initial []byte, limit int64) (_ *os.File, _ string, rotationErr error) {
	defer func() {
		if errors.Is(rotationErr, os.ErrPermission) || errors.Is(rotationErr, unix.EROFS) {
			rotationErr = ErrReadOnly
		}
	}()
	pending, recovery, err := Pending(path)
	if err != nil {
		return nil, "", err
	}
	if recovery {
		return nil, "", ErrRecoveryPending
	}
	if pending {
		return nil, "", ErrArchiveExists
	}
	_, pathErr := os.Lstat(path)
	missing := errors.Is(pathErr, os.ErrNotExist)
	if !missing && !Matches(current, path) {
		return nil, "", ErrMoved
	}
	if err := current.Sync(); err != nil {
		return nil, "", err
	}

	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return nil, "", err
	}
	defer dir.Close()
	next, err := os.OpenFile(nextPath(path), os.O_CREATE|os.O_EXCL|os.O_APPEND|os.O_RDWR, 0o600)
	if err != nil {
		return nil, "", err
	}
	installed := false
	defer func() {
		if !installed {
			if Matches(next, next.Name()) {
				os.Remove(next.Name())
			}
			next.Close()
		}
	}()
	if err := unix.Flock(int(next.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return nil, "", err
	}

	// Prepare the initial records before publishing either name. On failure,
	// the old file remains authoritative.
	if len(initial) != 0 {
		if _, err := next.Write(initial); err != nil {
			return nil, "", err
		}
	}
	if err := next.Sync(); err != nil {
		return nil, "", err
	}

	// Keep the old contents at the archive path before replacing the
	// active path. An existing archive must be collected or moved first.
	archive := ArchivePath(path)
	if missing {
		err = recoverArchive(current, path, limit)
	} else {
		err = os.Link(path, archive)
	}
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			err = ErrArchiveExists
		}
		return nil, "", err
	}
	// Only undo a redundant link. A recovered archive may be the last
	// durable copy if installation of the replacement fails.
	rollback := func(err error) error {
		if !missing && Matches(current, path) && Matches(current, archive) {
			return errors.Join(err, os.Remove(archive))
		}
		return err
	}
	if err := dir.Sync(); err != nil {
		return nil, "", rollback(err)
	}
	if !Matches(next, next.Name()) {
		return nil, "", rollback(ErrRecoveryPending)
	}
	if missing {
		// Never replace a file that appeared during recovery.
		err = unix.Renameat2(unix.AT_FDCWD, next.Name(), unix.AT_FDCWD, path, unix.RENAME_NOREPLACE)
		if errors.Is(err, os.ErrExist) {
			err = ErrMoved
		}
	} else if !Matches(current, path) {
		err = ErrMoved
	} else {
		err = os.Rename(next.Name(), path)
	}
	if err != nil {
		return nil, "", rollback(err)
	}
	installed = true
	// Adopt the new inode even when the rename could not be made durable.
	return next, archive, dir.Sync()
}

// recoverArchive copies the still-open file after an unlink or move. Publish
// only a complete private copy, without overwriting an earlier archive.
func recoverArchive(current *os.File, path string, limit int64) error {
	info, err := current.Stat()
	if err != nil {
		return err
	}
	if info.Size() > limit {
		return ErrTooLarge
	}
	saved, err := os.OpenFile(recoveryPath(path), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if Matches(saved, saved.Name()) {
			os.Remove(saved.Name())
		}
		saved.Close()
	}()
	if _, err := io.CopyN(saved, io.NewSectionReader(current, 0, info.Size()), info.Size()); err != nil {
		return err
	}
	if err := saved.Sync(); err != nil {
		return err
	}
	return unix.Renameat2(unix.AT_FDCWD, saved.Name(), unix.AT_FDCWD, ArchivePath(path), unix.RENAME_NOREPLACE)
}
