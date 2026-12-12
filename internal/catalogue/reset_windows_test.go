package catalogue

import (
	"errors"
	"net"
	"net/http"
	"os"
	"syscall"
	"testing"
)

func TestCatalogueFallsBackOnWinsockResetBeforeHeaders(t *testing.T) {
	c := testClient("https://catalogue.invalid/", catalogueRoundTrip(func(*http.Request) (*http.Response, error) {
		return nil, &net.OpError{
			Op: "read", Net: "tcp",
			Err: os.NewSyscallError("WSARecv", syscall.WSAECONNRESET),
		}
	}))
	if r, err := c.load(t.Context()); err != nil || r.Source() != Fallback {
		t.Fatalf("got %q, %v, want fallback", r.Source(), err)
	}
	c.options.AllowFallback = false
	if _, err := c.load(t.Context()); !errors.Is(err, ErrDownload) {
		t.Fatalf("got %v, want a download error without automatic fallback", err)
	}
}
