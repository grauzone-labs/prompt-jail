//go:build !linux && !windows

package cli

import "errors"

func discardInput(fd uintptr) error { return errors.ErrUnsupported }
