package audit

import (
	"encoding/binary"
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// A checkpoint follows its inode across a rename, never crossing into the
// next active file. The source's byte count advances when it appends a
// final summary, invalidating that checkpoint without a second write.
const countPrefix = "user.prompt-jail.blocked."

// SaveCount atomically replaces a fixed-size counter without changing any
// append-only records. Key must be a fixed event class chosen by the writer.
func SaveCount(file *os.File, key string, offset int64, count uint64) error {
	var data [16]byte
	binary.LittleEndian.PutUint64(data[:8], uint64(offset))
	binary.LittleEndian.PutUint64(data[8:], count)
	if err := unix.Fsetxattr(int(file.Fd()), countPrefix+key, data[:], 0); err != nil {
		return err
	}
	return file.Sync()
}

// LoadCount returns zero if no checkpoint applies to this file and offset.
func LoadCount(file *os.File, key string, offset int64) (uint64, error) {
	var data [16]byte
	n, err := unix.Fgetxattr(int(file.Fd()), countPrefix+key, data[:])
	if errors.Is(err, unix.ENODATA) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if n != len(data) {
		return 0, errors.New("invalid audit count checkpoint")
	}
	if binary.LittleEndian.Uint64(data[:8]) != uint64(offset) {
		return 0, nil
	}
	return binary.LittleEndian.Uint64(data[8:]), nil
}
