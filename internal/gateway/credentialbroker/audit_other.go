//go:build !linux

package credentialbroker

import (
	"errors"
	"io"
	"os"
)

// OpenAudit opens a private audit file in a Linux gateway container.
func OpenAudit(string, io.Writer) (*AuditFile, error) {
	return nil, errors.New("the credential broker runs in a Linux gateway container")
}

func rotateAuditFile(*os.File, string, []byte) (*os.File, string, error) {
	return nil, "", errors.New("the credential broker runs in a Linux gateway container")
}
