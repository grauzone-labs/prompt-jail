// Package relay copies raw streams without interpreting the protocol.
package relay

import (
	"errors"
	"io"
	"net"
)

// CloseWrite stops sending while continuing to receive when a connection
// supports a half-close.
func CloseWrite(conn net.Conn) error {
	if writer, ok := conn.(interface{ CloseWrite() error }); ok {
		return writer.CloseWrite()
	}
	return errors.ErrUnsupported
}

// CopyDirection copies from the source to the destination. On EOF it
// half-closes the destination where supported, leaving the reverse direction
// open to receive a reply. On an error it closes both connections.
func CopyDirection(dst, from net.Conn) {
	if _, err := io.Copy(dst, from); err == nil && CloseWrite(dst) == nil {
		return
	}
	dst.Close()
	from.Close()
}
