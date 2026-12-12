package relay

import (
	"bytes"
	"errors"
	"net"
	"testing"
)

type recordingConn struct {
	net.Conn
	data                bytes.Buffer
	closed, writeClosed bool
	writeCloseErr       error
}

func (c *recordingConn) Read(p []byte) (int, error)  { return c.data.Read(p) }
func (c *recordingConn) Write(p []byte) (int, error) { return c.data.Write(p) }
func (c *recordingConn) Close() error {
	c.closed = true
	return nil
}
func (c *recordingConn) CloseWrite() error {
	c.writeClosed = true
	return c.writeCloseErr
}

func TestCopyDirectionHalfClosesOnlyTheDestinationOnEOF(t *testing.T) {
	var src, dst recordingConn
	src.data.WriteString("request")
	CopyDirection(&dst, &src)
	if got := dst.data.String(); got != "request" {
		t.Errorf("copied %q, want request", got)
	}
	if !dst.writeClosed || dst.closed || src.writeClosed || src.closed {
		t.Error("EOF should close only the destination's write side")
	}
}

func TestCopyDirectionClosesBothConnectionsWhenHalfCloseFails(t *testing.T) {
	var src, dst recordingConn
	dst.writeCloseErr = errors.ErrUnsupported
	CopyDirection(&dst, &src)
	if !src.closed || !dst.closed {
		t.Error("a failed half-close should close both connections")
	}
}
