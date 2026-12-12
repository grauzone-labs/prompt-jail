//go:build !linux && !windows

package sandbox

import "os"

func tryLock(*os.File, int64, bool) (bool, error) {
	return false, checkChangeSupport()
}

func syncStateDirectory(*os.Root) error { return nil }

func renameNoReplace(*os.Root, string, string) error {
	return checkChangeSupport()
}
