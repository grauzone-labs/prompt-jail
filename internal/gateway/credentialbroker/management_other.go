//go:build !linux

package credentialbroker

import (
	"context"
	"errors"
	"net"
)

// dialManagement opens the private socket as the gateway user on Linux.
func dialManagement(context.Context, string) (net.Conn, error) {
	return nil, errors.New("the credential broker runs in a Linux gateway container")
}

func listenManagement(string) (net.Listener, func(), error) {
	return nil, nil, errors.New("the credential broker runs in a Linux gateway container")
}
