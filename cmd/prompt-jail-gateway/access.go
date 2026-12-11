package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"slices"
	"strings"

	"github.com/grauzone-labs/prompt-jail/internal/gateway/access"
)

func loadAccess(path string, egressAddresses []netip.Addr, inbound *access.Server) (*access.Server, error) {
	config, err := readAccessFile(path, egressAddresses)
	if err != nil {
		return inbound, err
	}
	if inbound == nil {
		return access.Start(config)
	}
	return inbound, inbound.Update(config)
}

func readAccessFile(path string, egressAddresses []netip.Addr) (access.Config, error) {
	var config access.Config
	file, err := os.Open(path)
	if err != nil {
		return config, fmt.Errorf("cannot open access configuration %q: %w", path, withoutPath(err))
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return config, fmt.Errorf("cannot inspect access configuration %q: %w", path, withoutPath(err))
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return config, errors.New("the access configuration must be a regular file accessible only to its owner")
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
	if err := decoder.Decode(&config); err != nil {
		var syntax *json.SyntaxError
		var wrongType *json.UnmarshalTypeError
		switch {
		case errors.As(err, &syntax):
			return config, fmt.Errorf("invalid JSON at byte %d in the access configuration", syntax.Offset)
		case errors.As(err, &wrongType):
			return config, fmt.Errorf("invalid JSON value at byte %d in the access configuration", wrongType.Offset)
		case strings.HasPrefix(err.Error(), "json: unknown field "):
			return config, errors.New("the access configuration has an unknown field")
		default:
			return config, errors.New("invalid access configuration JSON")
		}
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return config, errors.New("the access configuration must contain one JSON object")
	}
	if slices.Contains(egressAddresses, config.Listen.Addr().Unmap()) || slices.Contains(egressAddresses, config.AgentContainer.Unmap()) {
		return config, errors.New("the access listener and agent container cannot use a gateway egress address")
	}
	return config, nil
}
