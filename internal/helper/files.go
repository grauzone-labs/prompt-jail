//go:build linux && !android && (amd64 || arm64)

package helper

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"syscall"
)

// largestFile is the size up to which the helper reads a file. The files it
// reads hold a few lines.
const largestFile = 1 << 20

// readProtectedFile reads a regular file owned by root or the helper's user
// and refuses files writable by other users. Whoever places the file must
// protect its containing directory with the same ownership and write rules.
func readProtectedFile(path string) ([]byte, error) {
	// O_NONBLOCK: opening a named pipe must not make the helper wait for a
	// writer. It has no effect on reading a regular file.
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	// Ask the open file, not the path: the path could name another file by
	// the time it is read.
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	if err := checkProtection(path, info.Sys().(*syscall.Stat_t).Uid, info.Mode().Perm(), os.Geteuid()); err != nil {
		return nil, err
	}
	content, err := io.ReadAll(io.LimitReader(file, largestFile+1))
	if err != nil {
		return nil, err
	}
	if len(content) > largestFile {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, largestFile)
	}
	return content, nil
}

// checkProtection reports why a file with this owner and these access
// rights cannot be trusted by a helper that runs as the user with the ID
// helperUID, or nil. The file must belong to root or to that user, and no
// one else may be able to change it.
func checkProtection(path string, owner uint32, mode fs.FileMode, helperUID int) error {
	if owner != 0 && owner != uint32(helperUID) {
		return fmt.Errorf("%s belongs to the user with ID %d: it must belong to root or to the user the helper runs as; as root, \"chown root %s\" gives it to root", path, owner, path)
	}
	if mode&0o022 != 0 {
		return fmt.Errorf("%s can be changed by other users (mode %04o): take write access from group and others with \"chmod go-w %s\"", path, mode, path)
	}
	return nil
}
