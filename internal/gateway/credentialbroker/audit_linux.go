package credentialbroker

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// OpenAudit opens one gateway's private audit file for append. The writer
// refuses events that would exceed AuditFileLimit without discarding history.
func OpenAudit(path string) (*AuditFile, error) {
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
	if info, err := file.Stat(); err != nil || info.Size() > AuditFileLimit {
		file.Close()
		return nil, errors.New("the credential broker audit file exceeds its size limit or cannot be read")
	}
	audit := &AuditFile{file: file}
	if err := audit.readUsage(); err != nil {
		file.Close()
		return nil, errors.New("cannot read the credential broker audit file")
	}
	return audit, nil
}
