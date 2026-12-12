package catalogue

import (
	"errors"
	"syscall"
)

// Winsock reports a different error number from Go's portable ECONNRESET.
func isConnectionReset(err error) bool {
	return errors.Is(err, syscall.WSAECONNRESET) || errors.Is(err, syscall.ECONNRESET)
}
