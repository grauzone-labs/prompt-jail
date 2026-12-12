package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"reflect"
	"strings"
	"syscall"

	"github.com/grauzone-labs/prompt-jail/internal/gateway"
	"github.com/grauzone-labs/prompt-jail/internal/gateway/access"
)

// startOrReloadAccess opens the listener on first load, or applies the
// file to the running listener. A rejected file keeps the previous server.
func startOrReloadAccess(path string, egress *gateway.Gateway, inbound *access.Server) (*access.Server, error) {
	config, err := readAccessFile(path)
	if err != nil {
		return inbound, err
	}
	if inbound != nil {
		// Update rejects any change to the already checked endpoints.
		return inbound, inbound.Update(config)
	}
	if egress.ReservesAddress(config.Listen.Addr()) {
		return nil, errors.New("listen cannot use a gateway egress address or a workstation service address")
	}
	if egress.ReservesAddress(config.AgentContainer) {
		return nil, errors.New("agent_container cannot use a gateway egress address or a workstation service address")
	}
	var ports []uint16
	for _, endpoint := range egress.Endpoints() {
		ports = append(ports, endpoint.Address.Port())
	}
	return access.Start(config, ports...)
}

// readAccessFile reads the private JSON file without echoing its values.
func readAccessFile(path string) (access.Config, error) {
	var config access.Config
	// Check before opening so an accidental FIFO cannot block the gateway.
	info, err := os.Stat(path)
	if err != nil {
		return config, fmt.Errorf("cannot inspect access configuration %q: %w", path, withoutPath(err))
	}
	if err := checkAccessFileMode(path, info.Mode()); err != nil {
		return config, err
	}
	// Non-blocking open also covers a FIFO replacing the checked path.
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return config, fmt.Errorf("cannot open access configuration %q: %w", path, withoutPath(err))
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return config, fmt.Errorf("cannot inspect access configuration %q: %w", path, withoutPath(err))
	}
	if err := checkAccessFileMode(path, info.Mode()); err != nil {
		return config, err
	}
	const maxAccessFile = 64 << 10
	data, err := io.ReadAll(io.LimitReader(file, maxAccessFile+1))
	if err != nil {
		return config, fmt.Errorf("cannot read access configuration %q: %w", path, withoutPath(err))
	}
	if len(data) > maxAccessFile {
		return config, errors.New("the access configuration is larger than 64 KiB")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	// Decode the addresses as strings so their errors can name the field
	// without echoing a private configuration value.
	document := struct {
		*access.Config
		Listen         string `json:"listen"`
		AgentContainer string `json:"agent_container"`
	}{Config: &config}
	if err := decoder.Decode(&document); err != nil {
		var syntax *json.SyntaxError
		var wrongType *json.UnmarshalTypeError
		switch {
		case errors.Is(err, io.EOF):
			return config, errors.New("the access configuration is empty")
		case errors.Is(err, io.ErrUnexpectedEOF):
			return config, errors.New("the access configuration ends before the JSON object is complete")
		case errors.As(err, &syntax):
			return config, fmt.Errorf("invalid JSON at byte %d in the access configuration", syntax.Offset)
		case errors.As(err, &wrongType):
			return config, accessValueProblem(wrongType)
		case strings.HasPrefix(err.Error(), "json: unknown field "):
			return config, errors.New("the access configuration has an unknown field. See Inbound access in README.md for the supported fields")
		default:
			return config, errors.New("invalid access configuration JSON")
		}
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return config, errors.New("the access configuration must contain one JSON object")
	}
	config.Listen, err = netip.ParseAddrPort(document.Listen)
	if err != nil {
		return config, errors.New("listen needs an IP address and port, such as 127.0.0.1:7000")
	}
	config.AgentContainer, err = netip.ParseAddr(document.AgentContainer)
	if err != nil {
		return config, errors.New("agent_container needs an IP address, such as 127.0.0.3")
	}
	return config, nil
}

// accessValueProblem names only known top-level fields. A decoder error
// can otherwise include a private value or a user-supplied route key.
func accessValueProblem(err *json.UnmarshalTypeError) error {
	field, _, _ := strings.Cut(err.Field, ".")
	var expected string
	switch field {
	case "listen", "agent_container", "token":
		expected = "a JSON string"
	case "user_facing_ssh":
		expected = "true or false"
	case "user_facing_ssh_port":
		expected = "a whole number from 0 to 65535"
	case "routes":
		expected = "a JSON object that maps tool host names to port numbers"
		if err.Type.Kind() == reflect.Uint16 {
			expected = "port numbers from 1 to 65535"
		}
	default:
		return fmt.Errorf("invalid JSON value at byte %d in the access configuration", err.Offset)
	}
	return fmt.Errorf("invalid JSON value at byte %d in the access configuration. The %s field needs %s", err.Offset, field, expected)
}

// checkAccessFileMode checks that the access configuration is an owner-only
// regular file.
func checkAccessFileMode(path string, mode os.FileMode) error {
	if !mode.IsRegular() || mode.Perm()&0o077 != 0 {
		return fmt.Errorf("access configuration %q must be a regular file accessible only to its owner (use mode 0600)", path)
	}
	return nil
}
