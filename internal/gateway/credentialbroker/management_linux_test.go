package credentialbroker

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
)

func managementTestPath(t *testing.T) (string, string) {
	t.Helper()
	// Keep the socket path within Linux's Unix-domain socket address limit.
	dir, err := os.MkdirTemp("", "pj-management-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir, filepath.Join(dir, "manage.sock")
}

func TestManagementRefusesNonPrivateDirectory(t *testing.T) {
	dir, path := managementTestPath(t)
	active, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { active.Close() })
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if listener, unlock, err := listenManagement(path); err == nil {
		listener.Close()
		unlock()
		t.Fatal("management listener accepted a directory readable by other users")
	}
	if conn, err := dialManagement(t.Context(), path); err == nil {
		conn.Close()
		t.Fatal("management client accepted a directory readable by other users")
	}
}

func TestManagementChecksSocketPermissions(t *testing.T) {
	_, path := managementTestPath(t)
	listener, unlock, err := listenManagement(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unlock)
	t.Cleanup(func() { listener.Close() })
	if info, err := os.Lstat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("management listener did not create a mode 0600 socket")
	}
	if err := os.Chmod(path, 0o660); err != nil {
		t.Fatal(err)
	}
	if conn, err := dialManagement(t.Context(), path); err == nil {
		conn.Close()
		t.Fatal("management client accepted a socket accessible to the group")
	}
}

func TestManagementLeavesAnActiveSocketAndReplacesAStoppedOne(t *testing.T) {
	_, path := managementTestPath(t)
	active, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	active.SetUnlinkOnClose(false)
	t.Cleanup(func() { active.Close() })
	original, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if listener, unlock, err := listenManagement(path); err == nil {
		listener.Close()
		unlock()
		t.Fatal("management replaced a socket still in use")
	}
	if current, err := os.Stat(path); err != nil || !os.SameFile(original, current) {
		t.Fatal("active management socket changed")
	}
	if err := active.Close(); err != nil {
		t.Fatal(err)
	}
	listener, unlock, err := listenManagement(path)
	if err != nil {
		t.Fatalf("cannot replace the stopped management socket: %v", err)
	}
	t.Cleanup(unlock)
	t.Cleanup(func() { listener.Close() })
	conn, err := dialManagement(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
}

func TestReadTokenInputRequiresCleanEnd(t *testing.T) {
	var buf [5]byte
	if token, err := ReadTokenInput(iotest.OneByteReader(strings.NewReader("abcd")), buf[:]); err != nil || string(token) != "abcd" {
		t.Fatalf("short reads did not return a complete token: %v", err)
	}
	for _, reader := range []io.Reader{
		io.MultiReader(strings.NewReader("abc"), iotest.ErrReader(io.ErrUnexpectedEOF)),
		strings.NewReader("abcde"),
	} {
		if _, err := ReadTokenInput(reader, buf[:]); err == nil {
			t.Error("accepted a partial or oversized token")
		}
	}
}
