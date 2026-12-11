// Package relay copies raw streams without interpreting the protocol.
package relay

import (
	"io"
	"net"
)

// CopyDirection copies from the source to the destination. On EOF it
// half-closes the destination where
// supported, leaving the reverse direction open to receive a reply.
// On a copy or half-close error it closes both connections.
func CopyDirection(dst, from net.Conn) {
	_, err := io.Copy(dst, from)
	if sending, ok := dst.(interface{ CloseWrite() error }); ok && err == nil {
		if sending.CloseWrite() == nil {
			return
		}
	}
	dst.Close()
	from.Close()
}
