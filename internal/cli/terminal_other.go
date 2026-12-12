//go:build !linux && !windows && !darwin && !dragonfly && !freebsd && !netbsd && !openbsd

package cli

import "errors"

func discardInput(fd uintptr) error { return errors.ErrUnsupported }
