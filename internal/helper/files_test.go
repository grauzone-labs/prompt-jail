//go:build linux && !android && (amd64 || arm64)

package helper

import (
	"io/fs"
	"os"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// These tests look inside the helper, like those in process_test.go, for
// what the tests from the outside cannot reach on every system: a file of
// another user, which the tests cannot make without root, and a Linux that
// lacks a newer system call.

func TestFileIsTrustedOnlyIfRootOrTheHelpersUserOwnsItAndNoOtherCanChangeIt(t *testing.T) {
	const helper, another = 1000, 1001
	for _, tc := range []struct {
		name      string
		owner     uint32
		mode      fs.FileMode
		helperUID int
		want      string // part of the refusal, or empty for a trusted file
	}{
		{"file of root, helper is root", 0, 0o644, 0, ""},
		{"file of root, helper is another user", 0, 0o644, helper, ""},
		{"file of the helper's user", helper, 0o600, helper, ""},
		{"file of another user, helper is root", another, 0o644, 0, "belongs to the user with ID 1001"},
		{"file of another user", another, 0o644, helper, "belongs to the user with ID 1001"},
		{"file of root that the group can change", 0, 0o664, 0, "can be changed by other users (mode 0664)"},
		{"file of root that everyone can change", 0, 0o646, 0, "can be changed by other users (mode 0646)"},
		{"file of the helper's user that the group can change", helper, 0o620, helper, "can be changed by other users (mode 0620)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkProtection("/etc/prompt-jail/services.json", tc.owner, tc.mode, tc.helperUID)

			switch {
			case tc.want == "" && err != nil:
				t.Errorf("the file is refused: %v, want it trusted", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("checkProtection = %v, want a refusal that says %q", err, tc.want)
			}
		})
	}
}

// The way to keep open files from the services on a Linux without the
// system call close_range.
func TestOpenFilesAreMarkedOneByOneWhereLinuxCannotMarkThemAllAtOnce(t *testing.T) {
	// A file that a process started by this one would get: Dup returns a
	// copy of an open file without the mark.
	copied, err := syscall.Dup(int(os.Stdin.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(copied)
	if flags, err := unix.FcntlInt(uintptr(copied), unix.F_GETFD, 0); err != nil || flags&unix.FD_CLOEXEC != 0 {
		t.Fatalf("the copy has the flags %#x, %v, want it without the mark", flags, err)
	}

	if err := markOpenFilesCloseOnExec(copied); err != nil {
		t.Fatal(err)
	}

	if flags, err := unix.FcntlInt(uintptr(copied), unix.F_GETFD, 0); err != nil || flags&unix.FD_CLOEXEC == 0 {
		t.Errorf("the copy has the flags %#x, %v, want it marked", flags, err)
	}
}
