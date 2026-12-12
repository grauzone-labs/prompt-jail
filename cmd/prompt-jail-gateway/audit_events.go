package main

import (
	"errors"
	"fmt"
	"os"
)

const auditEventFileLimit = 16 << 20 // 16 MiB

type auditEventFile struct {
	*os.File
}

func openAuditEvents(path string) (*auditEventFile, error) {
	// Opening a device can have side effects. Check the path first and
	// verify the opened file too in case the path changed.
	original, err := os.Lstat(path)
	flags := os.O_APPEND | os.O_RDWR | auditEventOpenFlags
	switch {
	case err == nil && !original.Mode().IsRegular():
		return nil, fmt.Errorf("use a regular file for outbound audit events instead of %q", path)
	case errors.Is(err, os.ErrNotExist):
		flags |= os.O_CREATE | os.O_EXCL
	case err != nil:
		return nil, fmt.Errorf("cannot check the outbound audit event file %q: %w", path, withoutPath(err))
	}
	file, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		problem := fmt.Errorf("cannot open the outbound audit event file %q: %w", path, withoutPath(err))
		if errors.Is(err, os.ErrPermission) {
			if original == nil {
				return nil, fmt.Errorf("%w: give the gateway permission to create files in this directory", problem)
			}
			return nil, fmt.Errorf("%w: give the gateway read and write access to this file", problem)
		}
		return nil, problem
	}
	// Lock before taking the size used for the tail check. A previous
	// writer may have appended a fragment just before releasing its lock.
	err = lockAuditFile(file)
	if err == nil {
		err = checkAuditFile(file, original)
	}
	if err != nil {
		file.Close()
		return nil, err
	}
	return &auditEventFile{File: file}, nil
}

func checkAuditFile(file *os.File, original os.FileInfo) error {
	path := file.Name()
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("cannot check the outbound audit event file %q: %w", path, withoutPath(err))
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("use a regular file for outbound audit events instead of %q", path)
	}
	if original != nil && !os.SameFile(original, info) {
		return fmt.Errorf("the outbound audit event file %q changed while the gateway was opening it", path)
	}
	// Inspect the opened file, so a path replacement cannot substitute
	// another file between checking the last record and appending.
	if info.Size() > 0 {
		var last [1]byte
		if _, err := file.ReadAt(last[:], info.Size()-1); err != nil {
			return fmt.Errorf("cannot read the last byte of the outbound audit event file %q: %w", path, withoutPath(err))
		}
		if last[0] != '\n' {
			return fmt.Errorf("the outbound audit event file %q has no final newline: move it aside and restart the gateway", path)
		}
	}
	return nil
}

func (file *auditEventFile) Write(event []byte) (int, error) {
	info, err := file.Stat()
	if err != nil {
		return 0, err
	}
	if info.Size() > auditEventFileLimit-int64(len(event)) {
		return 0, errors.New("the outbound audit event file reached its 16 MiB limit: move it aside and restart the gateway")
	}
	return file.File.Write(event)
}
