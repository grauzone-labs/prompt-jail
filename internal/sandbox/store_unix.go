//go:build unix

package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

const recordOpenFlags = syscall.O_NONBLOCK | syscall.O_NOCTTY

// Check the open file even when the directory itself is private. A file
// moved in from elsewhere may still be writable by another account.
func verifyStateFile(file *os.File, info os.FileInfo) error {
	if info.Sys().(*syscall.Stat_t).Nlink > 1 {
		return errors.New("this file has another hard link. Verify the contents and restore a private copy")
	}
	if info.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
		return errors.New("restore a trusted copy owned by your account")
	}
	if info.Mode().Perm()&0022 != 0 {
		const advice = "verify this file against a trusted copy before removing group and other write access"
		if info.Name() == ".lock" {
			return errors.New(advice)
		}
		return errors.New(advice + chmodAdvice(file.Name()))
	}
	return nil
}

// Give a shell command only when the terminal can display the literal path.
func chmodAdvice(path string) string {
	for _, r := range path {
		if r == utf8.RuneError || !unicode.IsPrint(r) {
			return ""
		}
	}
	return ". Run chmod go-w -- '" + strings.ReplaceAll(path, "'", `'\''`) + "' in a POSIX shell"
}

// verifyStateDirectory refuses an existing directory that other users could
// write. Newly created state directories are private from the start.
func verifyStateDirectory(root *os.Root) error {
	info, err := root.Stat(".")
	if err != nil {
		return err
	}
	if info.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
		return errors.New("use a directory owned by your account")
	}
	if info.Mode().Perm()&0022 != 0 {
		const advice = "remove group and other write permissions before retrying"
		return directoryRejected{errors.New("unsafe state directory: " + advice + chmodAdvice(root.Name()))}
	}
	if err := verifyStateParents(root.Name()); err != nil {
		return err
	}
	return verifyDirectoryIdentity(root.Name(), info)
}

// A shared writable ancestor lets another account redirect a store, even
// when the store itself is private. A sticky directory protects existing
// entries from other writers, but not from the directory owner.
func verifyStateParents(dir string) error {
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if err := checkParents(filepath.Dir(absolute)); err != nil {
		return err
	}
	// During create, some components may not exist yet. Resolve the
	// nearest existing directory so a symlink cannot hide a shared parent.
	for path := absolute; ; path = filepath.Dir(path) {
		resolved, err := filepath.EvalSymlinks(path)
		if errors.Is(err, os.ErrNotExist) && path != "/" {
			continue
		}
		if err != nil {
			return err
		}
		if resolved == path {
			return nil
		}
		if path == absolute {
			resolved = filepath.Dir(resolved)
		}
		return checkParents(resolved)
	}
}

func checkParents(path string) error {
	var parents []string
	for path != "/" {
		parents = append(parents, path)
		path = filepath.Dir(path)
	}
	return checkParentChain(parents)
}

// Walk from the outermost directory inwards. A private directory blocks
// other accounts from reaching writable children. Still check every owner.
func checkParentChain(parents []string) error {
	if len(parents) == 0 {
		return nil
	}
	dir, err := os.OpenRoot(filepath.Dir(parents[len(parents)-1]))
	if err != nil {
		return err
	}
	defer func() { dir.Close() }()
	private := false
	for i := len(parents) - 1; i >= 0; i-- {
		parent := parents[i]
		name := filepath.Base(parent)
		info, err := dir.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		mode := info.Mode()
		if !trustedParentOwner(parent, mode, info.Sys().(*syscall.Stat_t).Uid) {
			return fmt.Errorf("untrusted owner of parent %q. Use a path owned by your account or root", parent)
		}
		// Pin the next component before going deeper. A trusted symlink
		// may point outside this parent. verifyStateParents checks the
		// resolved chain separately, including the target's ancestors.
		var next *os.Root
		if mode&os.ModeSymlink != 0 {
			var target os.FileInfo
			target, err = os.Stat(parent)
			if err != nil {
				return err
			}
			if !target.IsDir() {
				return fmt.Errorf("state parent %q must point to a directory", parent)
			}
			next, err = os.OpenRoot(parent)
			if err != nil {
				return err
			}
			info = target
		} else if info.IsDir() {
			next, err = dir.OpenRoot(name)
		} else {
			return fmt.Errorf("state parent %q must be a directory", parent)
		}
		if err != nil {
			return err
		}
		dir.Close()
		dir = next
		opened, err := dir.Stat(".")
		if err != nil {
			return err
		}
		if !os.SameFile(info, opened) {
			return fmt.Errorf("state parent %q changed during verification. Retry after other changes finish", parent)
		}
		if mode&os.ModeSymlink != 0 {
			continue
		}
		mode = opened.Mode()
		if !private && mode.Perm()&0022 != 0 && mode&os.ModeSticky == 0 {
			return fmt.Errorf("unsafe parent directory %q. Use a private state directory under your home directory", parent)
		}
		if mode.Perm()&0077 == 0 && info.Sys().(*syscall.Stat_t).Uid == uint32(os.Getuid()) {
			private = true
		}
	}
	return nil
}

// A single-user namespace can show the host's root as an unmapped UID.
// In that case trust only the sticky system /tmp with the same owner as /.
// Other unmapped accounts are indistinguishable, so reject them elsewhere.
func trustedParentOwner(path string, mode os.FileMode, uid uint32) bool {
	if uid == 0 || uid == uint32(os.Getuid()) {
		return true
	}
	root, err := os.Stat("/")
	return err == nil && systemTempOwner(path, mode, uid, root.Sys().(*syscall.Stat_t).Uid)
}

func systemTempOwner(path string, mode os.FileMode, uid, rootUID uint32) bool {
	return path == "/tmp" && mode.IsDir() && mode&os.ModeSticky != 0 && uid == rootUID
}
