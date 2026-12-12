package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

func tryLock(file *os.File, offset int64, exclusive bool) (bool, error) {
	// Locking beyond EOF does not grow the file.
	flags := uint32(windows.LOCKFILE_FAIL_IMMEDIATELY)
	if exclusive {
		flags |= windows.LOCKFILE_EXCLUSIVE_LOCK
	}
	pos := windows.Overlapped{Offset: uint32(offset), OffsetHigh: uint32(offset >> 32)}
	err := windows.LockFileEx(windows.Handle(file.Fd()), flags, 0, 1, 0, &pos)
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return false, nil
	}
	return err == nil, err
}

func unlockByte(file *os.File, offset int64) error {
	pos := windows.Overlapped{Offset: uint32(offset), OffsetHigh: uint32(offset >> 32)}
	return windows.UnlockFileEx(windows.Handle(file.Fd()), 0, 1, 0, &pos)
}

const recordOpenFlags = 0

func verifyStateParents(dir string) error {
	return withStatePath(dir, nil)
}

// Hold each component open without FILE_SHARE_DELETE until the leaf has
// been verified. This prevents a parent being renamed beneath the walk.
// Before creation, checkLeaf is nil and the path may end in missing folders.
func withStatePath(dir string, checkLeaf func() error) error {
	path, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	var chain []string
	for {
		chain = append(chain, path)
		parent := filepath.Dir(path)
		if parent == path {
			break
		}
		path = parent
	}
	for i := len(chain) - 1; i >= 0; i-- {
		child := ""
		if i > 0 {
			child = chain[i-1]
		}
		name, err := windows.UTF16PtrFromString(chain[i])
		if err != nil {
			return err
		}
		// Open a junction itself so we can refuse it before following it.
		handle, err := windows.CreateFile(name, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil,
			windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
		if err != nil {
			if checkLeaf == nil && (errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND)) {
				return nil
			}
			return fmt.Errorf("cannot open state path %q: %w", chain[i], err)
		}
		defer windows.CloseHandle(handle)
		if err := inspectStatePath(handle, child, user.User.Sid); err != nil {
			return fmt.Errorf("cannot use state path %q: %w", chain[i], err)
		}
	}
	if checkLeaf != nil {
		return checkLeaf()
	}
	return nil
}

func inspectStatePath(handle windows.Handle, child string, user *windows.SID) error {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return err
	}
	if err := checkDirectoryAttributes(info.FileAttributes); err != nil || child == "" {
		return err
	}
	sd, err := objectSecurity(handle)
	if err != nil {
		return err
	}
	if err := verifyParentAccess(sd, user); err != nil {
		return err
	}
	// A new component needs a private parent. Otherwise another writer
	// could create a junction at that name before MkdirAll.
	if _, err := os.Lstat(child); errors.Is(err, os.ErrNotExist) {
		return verifyWriters(sd, user)
	} else {
		return err
	}
}

func checkDirectoryAttributes(attributes uint32) error {
	if attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return errors.New("use a state path without junctions or other reparse points")
	}
	if attributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return errors.New("use a directory for each component of the state path")
	}
	return nil
}

func objectSecurity(handle windows.Handle) (*windows.SECURITY_DESCRIPTOR, error) {
	return windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
}

// System directories may allow users to create unrelated children. Refuse
// rights that would let another account redirect or replace an existing path.
func verifyParentAccess(sd *windows.SECURITY_DESCRIPTOR, user *windows.SID) error {
	owner, _, err := sd.Owner()
	if err != nil {
		return err
	}
	if owner == nil || !trustedParentAccount(owner, user) {
		return errors.New("use a parent directory owned by your account, administrators, the system or TrustedInstaller")
	}
	const replaceMask = windows.GENERIC_ALL | windows.GENERIC_WRITE | windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER | windows.FILE_WRITE_ATTRIBUTES | deleteChild
	return checkGrants(sd, user, replaceMask, false)
}

// System volume roots may belong to the Windows Modules Installer.
// Resolve the local service account once, and fail closed on lookup errors.
var installerSID = sync.OnceValue(func() *windows.SID {
	sid, _, _, err := windows.LookupSID("", `NT SERVICE\TrustedInstaller`)
	if err != nil {
		return nil
	}
	return sid
})

func trustedParentAccount(sid, user *windows.SID) bool {
	if trustedAccount(sid, user) {
		return true
	}
	installer := installerSID()
	return installer != nil && sid.Equals(installer)
}

func trustedAccount(sid, user *windows.SID) bool {
	return sid.Equals(user) || sid.IsWellKnown(windows.WinLocalSystemSid) || sid.IsWellKnown(windows.WinBuiltinAdministratorsSid)
}

const deleteChild = 0x40 // FILE_DELETE_CHILD

// Verify the owner of the directory we opened, even when LOCALAPPDATA
// points outside the current user's profile.
func verifyStateDirectory(root *os.Root) error {
	return withStatePath(root.Name(), func() error { return verifyStoreHandle(root) })
}

func verifyStoreHandle(root *os.Root) error {
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := verifyOwnedObject(dir); err != nil {
		return err
	}
	info, err := dir.Stat()
	if err != nil {
		return err
	}
	return verifyDirectoryIdentity(root.Name(), info)
}

func verifyStateFile(file *os.File, _ os.FileInfo) error {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &info); err != nil {
		return err
	}
	if info.NumberOfLinks > 1 {
		return hardLinkError(file)
	}
	return verifyOwnedObject(file)
}

func verifyOwnedObject(file *os.File) error {
	sd, err := objectSecurity(windows.Handle(file.Fd()))
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return err
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	if owner == nil || !owner.Equals(user.User.Sid) {
		return errors.New("use a path owned by your account")
	}
	return verifyWriters(sd, owner)
}

// Reject grants of write access to other accounts, including grants that
// newly created records would inherit. Do not try to offset allow entries
// against deny entries or to infer the membership of arbitrary groups.
func verifyWriters(sd *windows.SECURITY_DESCRIPTOR, owner *windows.SID) error {
	const writeMask = windows.GENERIC_ALL | windows.GENERIC_WRITE | windows.DELETE | windows.WRITE_DAC |
		windows.WRITE_OWNER | windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.FILE_WRITE_EA |
		windows.FILE_WRITE_ATTRIBUTES | deleteChild
	return checkGrants(sd, owner, writeMask, true)
}

func checkGrants(sd *windows.SECURITY_DESCRIPTOR, user *windows.SID, mask windows.ACCESS_MASK, checkInheritance bool) error {
	refused := errors.New("use a private path that only your account, administrators and the system can change")
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		return refused
	}
	trusted := trustedAccount
	if !checkInheritance {
		trusted = trustedParentAccount
	}
	for i := uint16(0); i < acl.AceCount; i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, uint32(i), &ace); err != nil {
			return err
		}
		switch ace.Header.AceType {
		case windows.ACCESS_DENIED_ACE_TYPE:
			continue
		case windows.ACCESS_ALLOWED_ACE_TYPE:
			if ace.Mask&mask == 0 {
				continue
			}
		default:
			return refused
		}
		// In an ACCESS_ALLOWED_ACE, SidStart is the beginning of the SID.
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if trusted(sid, user) {
			continue
		}
		if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 && (!checkInheritance || sid.IsWellKnown(windows.WinCreatorOwnerSid)) {
			continue
		}
		return refused
	}
	return nil
}

// The record file is synced before publishing. Windows does not support
// syncing a directory through Go's file API.
func syncStateDirectory(*os.Root) error { return nil }

// Both names are relative to the verified store handle. FileRenameInformation
// refuses an existing destination when ReplaceIfExists is zero.
func renameNoReplace(root *os.Root, source, destination string) error {
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	name, err := windows.NewNTUnicodeString(source)
	if err != nil {
		return err
	}
	attrs := windows.OBJECT_ATTRIBUTES{
		RootDirectory: windows.Handle(dir.Fd()),
		ObjectName:    name,
		Attributes:    windows.OBJ_CASE_INSENSITIVE,
	}
	attrs.Length = uint32(unsafe.Sizeof(attrs))
	var file windows.Handle
	var status windows.IO_STATUS_BLOCK
	err = windows.NtCreateFile(&file, windows.DELETE|windows.SYNCHRONIZE, &attrs, &status, nil, 0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, windows.FILE_OPEN,
		windows.FILE_OPEN_REPARSE_POINT|windows.FILE_NON_DIRECTORY_FILE|windows.FILE_SYNCHRONOUS_IO_NONALERT, 0, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(file)

	var info struct {
		ReplaceIfExists byte
		RootDirectory   windows.Handle
		FileNameLength  uint32
		FileName        [256]uint16
	}
	target, err := windows.UTF16FromString(destination)
	if err != nil || len(target) > len(info.FileName) {
		return os.ErrInvalid
	}
	info.RootDirectory = attrs.RootDirectory
	info.FileNameLength = uint32(2 * (len(target) - 1))
	copy(info.FileName[:], target)
	err = windows.NtSetInformationFile(file, &status, (*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), windows.FileRenameInformation)
	if errors.Is(err, windows.STATUS_OBJECT_NAME_COLLISION) {
		return os.ErrExist
	}
	if st, ok := err.(windows.NTStatus); ok {
		return st.Errno()
	}
	return err
}
