//go:build !linux

package audit

import (
	"errors"
	"os"
)

var errUnsupported = errors.New("the audit file requires a Linux gateway container")

// Open is supported only in a Linux gateway.
func Open(string) (*os.File, error) { return nil, errUnsupported }

// Rotate is supported only in a Linux gateway.
func Rotate(*os.File, string, []byte, int64) (*os.File, string, error) {
	return nil, "", errUnsupported
}

// SaveCount requires Linux user extended attributes.
func SaveCount(*os.File, string, int64, uint64) error { return errUnsupported }

// LoadCount requires Linux user extended attributes.
func LoadCount(*os.File, string, int64) (uint64, error) { return 0, errUnsupported }
