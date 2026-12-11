package main

import (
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

func openAuditEvents(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("cannot open the egress audit event file %q: %w", path, withoutPath(err))
	}
	return file, nil
}
