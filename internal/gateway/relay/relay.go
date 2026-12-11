// Package relay copies raw streams without interpreting the protocol.
package relay

import (
	"io"
	"net"
)

// HalfCloser stops sending while continuing to receive.
type HalfCloser interface{ CloseWrite() error }

// CopyDirection copies from the source to the destination. On EOF it
// half-closes the destination where supported, leaving the reverse direction
// open to receive a reply.
// On a copy or half-close error it closes both connections.
func CopyDirection(dst, from net.Conn) {
	_, err := io.Copy(dst, from)
	if sending, ok := dst.(HalfCloser); ok && err == nil {
		if sending.CloseWrite() == nil {
			return
		}
	}
	dst.Close()
	from.Close()
}
