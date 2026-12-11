//go:build !linux

package credentialbroker

import (
	"errors"
)

// OpenAudit opens a private audit file in a Linux gateway container.
func OpenAudit(string) (*AuditFile, error) {
	return nil, errors.New("the credential broker runs in a Linux gateway container")
}
