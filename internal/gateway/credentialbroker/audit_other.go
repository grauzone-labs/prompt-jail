//go:build !linux

package credentialbroker

import (
	"errors"
	"io"
)

// OpenAudit opens a private audit file in a Linux gateway container.
func OpenAudit(string) (io.WriteCloser, error) {
	return nil, errors.New("the credential broker runs in a Linux gateway container")
}
