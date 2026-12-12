//go:build !unix && !windows

package sandbox

import (
	"errors"
	"os"
)

const recordOpenFlags = 0

func verifyStateParents(string) error { return nil }

func verifyStateDirectory(*os.Root) error {
	return errors.New("cannot verify state directory ownership on this operating system. Use Linux or Windows")
}

func verifyStateFile(*os.File, os.FileInfo) error {
	return errors.New("cannot verify file ownership on this operating system")
}
