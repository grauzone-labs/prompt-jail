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

	"github.com/grauzone-labs/prompt-jail/internal/gateway/access"
)

type accessFile struct {
	access.Options
	access.Policy
}

func reloadAccess(path string, internal []netip.Addr, options access.Options, inbound *access.Server) error {
	config, err := readAccessFile(path, internal)
	if err != nil {
		return err
	}
	if config.Options != options {
		return errors.New("the access listener and agent container addresses can change only at startup")
	}
	return inbound.SetPolicy(config.Policy)
}

func readAccessFile(path string, internal []netip.Addr) (accessFile, error) {
	var config accessFile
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
		return config, errors.New("invalid access configuration JSON")
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return config, errors.New("the access configuration must contain one JSON object")
	}
	if slices.Contains(internal, config.Listen.Addr().Unmap()) || slices.Contains(internal, config.Agent.Unmap()) {
		return config, errors.New("the access listener and agent container cannot use a gateway egress address")
	}
	return config, nil
}
