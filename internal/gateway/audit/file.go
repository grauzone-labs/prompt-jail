// Package audit owns the Linux file operations shared by gateway event
// sources. Each source locks its own file on the audit volume (ADR 0010).
// The source defines the records and limits, serializes writes and rotation,
// and must confirm file and directory syncs before allowing an audited action.
//
// Collection takes the immutable .previous archive after rotation. The
// collector must preserve it until acknowledged and vacate that single slot
// before the next rotation. Keeping one archive bounds space while the
// workstation is offline. The writer never overwrites uncollected records.
package audit

import (
	"errors"
	"os"
	"path/filepath"
)

// Rotation errors that callers can translate into management responses.
var (
	ErrArchiveExists = errors.New("an audit archive already exists")
	ErrReadOnly      = errors.New("the audit directory is not writable")
	ErrMoved         = errors.New("the active audit file was moved or replaced")
	ErrTooLarge      = errors.New("the missing audit file exceeds its recovery limit")
)

// ArchivePath names the single archive reserved for path.
func ArchivePath(path string) string { return path + ".previous" }

// SyncDirectory makes directory changes around path durable.
func SyncDirectory(path string) error {
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// Matches checks the directory entry itself, without following a symlink.
func Matches(current *os.File, path string) bool {
	info, err := os.Lstat(path)
	opened, statErr := current.Stat()
	return err == nil && statErr == nil && os.SameFile(info, opened)
}
