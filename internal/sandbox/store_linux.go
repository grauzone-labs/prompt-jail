package sandbox

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

func tryLock(file *os.File, offset int64, exclusive bool) (bool, error) {
	// An open-file-description lock belongs to this handle. Closing a
	// different handle in this process must not release it.
	mode := int16(unix.F_RDLCK)
	if exclusive {
		mode = unix.F_WRLCK
	}
	err := setByteLock(file, offset, mode)
	if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EACCES) {
		return false, nil
	}
	return err == nil, err
}

func unlockByte(file *os.File, offset int64) error {
	return setByteLock(file, offset, unix.F_UNLCK)
}

func setByteLock(file *os.File, offset int64, mode int16) error {
	region := unix.Flock_t{Type: mode, Whence: 0, Start: offset, Len: 1}
	for {
		err := unix.FcntlFlock(file.Fd(), unix.F_OFD_SETLK, &region)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

func syncStateDirectory(root *os.Root) error {
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func renameNoReplace(root *os.Root, source, destination string) error {
	dir, err := root.OpenFile(".", unix.O_PATH|unix.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	defer dir.Close()
	fd := int(dir.Fd())
	return renameError(unix.Renameat2(fd, source, fd, destination, unix.RENAME_NOREPLACE))
}

// A plain rename would overwrite a destination created by a concurrent writer.
func renameError(err error) error {
	switch err {
	case unix.ENOSYS, unix.EINVAL, unix.EOPNOTSUPP:
		return fmt.Errorf("cannot safely rename the file (%w). The Linux kernel and state directory filesystem must support RENAME_NOREPLACE", err)
	default:
		return err
	}
}
