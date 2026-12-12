//go:build darwin || dragonfly || freebsd || netbsd || openbsd

package cli

import "golang.org/x/sys/unix"

func discardInput(fd uintptr) error {
	// TIOCFLUSH takes a pointer to a mask. FREAD selects input only.
	const fRead = 1
	return unix.IoctlSetPointerInt(int(fd), unix.TIOCFLUSH, fRead)
}
