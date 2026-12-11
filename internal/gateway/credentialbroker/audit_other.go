//go:build !linux

package credentialbroker

import (
	"errors"
	"os"
)

// OpenAudit opens a private audit file in a Linux gateway container.
func OpenAudit(string) (*AuditFile, error) {
	return nil, errors.New("the credential broker runs in a Linux gateway container")
}

func rotateAuditFile(*os.File, string) (*os.File, string, error) {
	return nil, "", errors.New("the credential broker runs in a Linux gateway container")
}
