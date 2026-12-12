package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestStateDirectoryWriteAccess(t *testing.T) {
	user, err := windows.StringToSid("S-1-5-21-1-2-3-1001")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, dacl string
		allowed    bool
	}{
		{"owner and administrators", "D:(A;;FA;;;S-1-5-21-1-2-3-1001)(A;;FA;;;BA)(A;;FA;;;SY)", true},
		{"read only", "D:(A;;FR;;;WD)", true},
		{"world writable", "D:(A;;FW;;;WD)", false},
		{"other user", "D:(A;;FA;;;S-1-5-21-1-2-3-1002)", false},
		{"inherited writes", "D:(A;OICIIO;FW;;;BU)", false},
		{"no DACL", "O:SY", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sd, err := windows.SecurityDescriptorFromString(tc.dacl)
			if err != nil {
				t.Fatal(err)
			}
			if err := verifyWriters(sd, user); (err == nil) != tc.allowed {
				t.Errorf("verifyWriters = %v, want allowed = %t", err, tc.allowed)
			}
		})
	}
}

func TestParentDirectoryAccess(t *testing.T) {
	user, err := windows.StringToSid("S-1-5-21-1-2-3-1001")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sddl string
		allowed    bool
	}{
		{"system directory", "O:SYD:(A;;FA;;;SY)(A;;FA;;;BA)(A;;FR;;;BU)", true},
		{"user directory", "O:S-1-5-21-1-2-3-1001D:(A;;FA;;;S-1-5-21-1-2-3-1001)", true},
		{"other owner", "O:S-1-5-21-1-2-3-1002D:(A;;FR;;;WD)", false},
		{"other user may delete children", "O:SYD:(A;;0x40;;;BU)", false},
		{"other user may take ownership", "O:SYD:(A;;WO;;;BU)", false},
		{"other user may change permissions", "O:SYD:(A;;WD;;;BU)", false},
		{"unrestricted", "O:SY", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sd, err := windows.SecurityDescriptorFromString(tc.sddl)
			if err != nil {
				t.Fatal(err)
			}
			if err := verifyParentAccess(sd, user); (err == nil) != tc.allowed {
				t.Errorf("verifyParentAccess = %v, want allowed = %v", err, tc.allowed)
			}
		})
	}
}

func TestStatePathRejectsJunctions(t *testing.T) {
	if err := checkDirectoryAttributes(windows.FILE_ATTRIBUTE_DIRECTORY | windows.FILE_ATTRIBUTE_REPARSE_POINT); err == nil {
		t.Fatal("accepted a junction in the state path")
	}
	if err := checkDirectoryAttributes(windows.FILE_ATTRIBUTE_DIRECTORY); err != nil {
		t.Fatal(err)
	}
}

func TestLocalAppDataRecordAndLock(t *testing.T) {
	// Use a real inherited DACL, directory handles and Windows lock.
	base := t.TempDir()
	t.Setenv("LOCALAPPDATA", base)
	dir, err := StateDir()
	if err != nil || dir != filepath.Join(base, "prompt-jail", "sandboxes") {
		t.Fatalf("StateDir = %q, %v", dir, err)
	}
	if err := verifyStateParents(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	want := Record{Name: "demo", ID: "demo-id", Backend: "podman"}
	if err := withLock(t.Context(), dir, want.Name, func(root *os.Root) error {
		_, err := writeRecord(root, want)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	l := Lifecycle{Dir: dir}
	listing, err := l.List(t.Context())
	if err != nil || len(listing.RecordErrors) != 0 || len(listing.Sandboxes) != 1 || listing.Sandboxes[0].Record != want {
		t.Fatalf("listing = %+v, error = %v", listing, err)
	}
	for _, name := range []string{recordFile(want.Name), ".lock"} {
		path := filepath.Join(dir, name)
		if err := os.Link(path, path+".alias"); err != nil {
			t.Fatal(err)
		}
	}
	listing, err = l.List(t.Context())
	if err != nil || len(listing.RecordErrors) != 1 || listing.RecordErrors[0].Kind != RecordUnsafe {
		t.Errorf("hard-linked record: %v, %v", listing, err)
	}
	if err := withLock(t.Context(), dir, want.Name, func(*os.Root) error { return nil }); err == nil || !strings.Contains(err.Error(), "hard link") {
		t.Errorf("hard-linked lock: %v", err)
	}
}

func TestStatePathRejectsRealJunction(t *testing.T) {
	base := t.TempDir()
	if err := os.Mkdir(filepath.Join(base, "target"), 0700); err != nil {
		t.Fatal(err)
	}
	// A directory junction needs no developer mode. Use only fixed names
	// relative to the test directory, never paths from the environment.
	cmd := exec.CommandContext(t.Context(), "cmd.exe", "/d", "/c", "mklink", "/J", "link", "target")
	cmd.Dir = base
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("make test junction: %v: %s", err, out)
	}
	junction := filepath.Join(base, "link")
	for _, path := range []string{junction, filepath.Join(junction, "store")} {
		if err := verifyStateParents(path); err == nil || !strings.Contains(err.Error(), "reparse") {
			t.Errorf("verifyStateParents(%q) = %v", path, err)
		}
	}
}

func TestTrustedInstallerCanOwnAParent(t *testing.T) {
	sid, _, _, err := windows.LookupSID("", `NT SERVICE\TrustedInstaller`)
	if err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString("O:" + sid.String() + "D:(A;;FA;;;" + sid.String() + ")")
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyParentAccess(sd, user.User.Sid); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsDirectoryIdentityUsesTheOpenHandle(t *testing.T) {
	// Windows may refuse to rename an open directory. Model the two
	// identities with separate directories so the check runs either way.
	dir, other := t.TempDir(), t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	file, err := root.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyDirectoryIdentity(dir, info); err != nil {
		t.Fatal(err)
	}
	if err := verifyDirectoryIdentity(other, info); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("mismatched directory: %v", err)
	}
}

func TestParentStaysPinnedUntilLeafVerificationFinishes(t *testing.T) {
	base := t.TempDir()
	parent := filepath.Join(base, "parent")
	leaf := filepath.Join(parent, "leaf")
	if err := os.MkdirAll(leaf, 0700); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(base, "moved")
	checked := false
	err := withStatePath(leaf, func() error {
		checked = true
		if err := os.Rename(parent, moved); err == nil {
			t.Fatal("parent could be replaced during leaf verification")
		}
		return nil
	})
	if err != nil || !checked {
		t.Fatalf("leaf verification: checked=%v, err=%v", checked, err)
	}
	if err := os.Rename(parent, moved); err != nil {
		t.Fatalf("parent handle was not released: %v", err)
	}
}
