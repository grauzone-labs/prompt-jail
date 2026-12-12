package credentialbroker

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func openManagementDirectory(socket string) (*os.File, error) {
	if !filepath.IsAbs(socket) || filepath.Clean(socket) != socket {
		return nil, errInvalidSocketPath
	}
	dir, err := os.Open(filepath.Dir(socket))
	if err != nil {
		return nil, errors.New("cannot open the credential broker management directory. Check that it exists and the gateway user can access it")
	}
	info, err := dir.Stat()
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 ||
		info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		dir.Close()
		return nil, errors.New("the credential broker management directory must be private and owned by the gateway user")
	}
	return dir, nil
}

// dialManagement opens the private socket as the gateway user.
func dialManagement(ctx context.Context, socket string) (net.Conn, error) {
	dir, err := openManagementDirectory(socket)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	info, err := os.Lstat(socket)
	if err != nil || info.Mode()&os.ModeSocket == 0 || info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("the gateway's private management socket is unavailable")
	}
	return (&net.Dialer{}).DialContext(ctx, "unix", socket)
}

func listenManagement(socket string) (net.Listener, func(), error) {
	dir, err := openManagementDirectory(socket)
	if err != nil {
		return nil, nil, err
	}
	// The lock is tied to the open directory. It protects the socket across
	// concurrent starts, and the kernel releases it when the gateway exits.
	closeDir := true
	defer func() {
		if closeDir {
			dir.Close()
		}
	}()
	if err := unix.Flock(int(dir.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return nil, nil, errors.New("cannot lock the credential broker management directory. Check whether another gateway is using it")
	}
	if err := removeStaleSocket(socket); err != nil {
		return nil, nil, err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		return nil, nil, errors.New("cannot open the credential broker management socket. Check the path length and directory write permissions")
	}
	if err := os.Chmod(socket, 0o600); err != nil {
		listener.Close()
		return nil, nil, errors.New("cannot restrict the credential broker management socket")
	}
	closeDir = false
	return listener, func() { dir.Close() }, nil
}

func removeStaleSocket(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || info.Mode()&os.ModeSocket == 0 {
		return errors.New("the credential broker management socket path is already in use")
	}
	connection, err := net.DialTimeout("unix", path, time.Second)
	if err == nil {
		connection.Close()
	}
	if !errors.Is(err, unix.ECONNREFUSED) {
		return errors.New("the credential broker management socket is already in use")
	}
	if err := os.Remove(path); err != nil {
		return errors.New("cannot remove the stopped credential broker's management socket")
	}
	return nil
}
