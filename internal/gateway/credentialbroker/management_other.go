//go:build !linux

package credentialbroker

import (
	"errors"
	"net"
)

func listenManagement(string) (net.Listener, func(), error) {
	return nil, nil, errors.New("the credential broker runs in a Linux gateway container")
}
