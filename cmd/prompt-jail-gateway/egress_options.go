package main

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"

	"github.com/grauzone-labs/prompt-jail/internal/gateway"
)

func parseTCPForward(value string) (gateway.TCPForward, error) {
	listen, destination, found := strings.Cut(value, "=")
	host, target, splitErr := net.SplitHostPort(destination)
	from, fromErr := strconv.ParseUint(listen, 10, 16)
	to, toErr := strconv.ParseUint(target, 10, 16)
	if !found || splitErr != nil || host == "" || fromErr != nil || toErr != nil || from == 0 || to == 0 {
		return gateway.TCPForward{}, fmt.Errorf("invalid --forward value %q: use gateway-port=host:port, such as 15432=db.example:5432", value)
	}
	return gateway.TCPForward{ListenPort: uint16(from), Host: host, Port: uint16(to)}, nil
}

func parseWorkstationService(value string) (gateway.WorkstationService, error) {
	name, address, found := strings.Cut(value, "=")
	to, err := netip.ParseAddrPort(address)
	if !found || name == "" || err != nil || to.Port() == 0 {
		return gateway.WorkstationService{}, fmt.Errorf("invalid --workstation-service value %q: use name=address:port, such as model=192.0.2.7:11434", value)
	}
	return gateway.WorkstationService{Name: name, Destination: to}, nil
}

const auditEventFileLimit = 16 << 20 // 16 MiB

type auditEventFile struct {
	*os.File
}

func openAuditEvents(path string) (*auditEventFile, error) {
	// A write-only open of a named pipe can wait indefinitely for a reader.
	original, err := os.Lstat(path)
	flags := os.O_APPEND | os.O_WRONLY | auditEventOpenFlags
	switch {
	case err == nil && !original.Mode().IsRegular():
		return nil, fmt.Errorf("use a regular file for outbound audit events instead of %q", path)
	case errors.Is(err, os.ErrNotExist):
		flags |= os.O_CREATE | os.O_EXCL
	case err != nil:
		return nil, fmt.Errorf("cannot check the outbound audit event file %q: %w", path, withoutPath(err))
	}
	file, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		return nil, fmt.Errorf("cannot open the outbound audit event file %q: %w", path, withoutPath(err))
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, fmt.Errorf("cannot check the outbound audit event file %q: %w", path, withoutPath(err))
	}
	if !info.Mode().IsRegular() {
		file.Close()
		return nil, fmt.Errorf("use a regular file for outbound audit events instead of %q", path)
	}
	if original != nil && !os.SameFile(original, info) {
		file.Close()
		return nil, fmt.Errorf("the outbound audit event file %q changed while the gateway was opening it", path)
	}
	return &auditEventFile{File: file}, nil
}

func (file *auditEventFile) Write(event []byte) (int, error) {
	info, err := file.Stat()
	if err != nil {
		return 0, err
	}
	if info.Size() > auditEventFileLimit-int64(len(event)) {
		return 0, errors.New("the outbound audit event file reached its 16 MiB limit: move it aside and restart the gateway")
	}
	return file.File.Write(event)
}
