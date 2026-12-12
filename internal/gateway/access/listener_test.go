package access

import (
	"errors"
	"net"
	"net/netip"
	"testing"
	"testing/synctest"
)

func TestAccessConnectionLimitReleasesOnlyClosedConnections(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		listener := limitConnections(pipeListener{}, netip.Addr{})
		defer listener.Close()
		const wantedLimit = 512
		accepted := make([]net.Conn, 0, wantedLimit)
		for range wantedLimit {
			conn, err := listener.Accept()
			if err != nil {
				t.Fatal(err)
			}
			accepted = append(accepted, conn)
			defer conn.Close()
		}

		type result struct {
			conn net.Conn
			err  error
		}
		next := make(chan result, 1)
		accept := func() {
			conn, err := listener.Accept()
			next <- result{conn, err}
		}
		go accept()
		synctest.Wait()
		select {
		case got := <-next:
			if got.conn != nil {
				got.conn.Close()
			}
			t.Fatalf("the %dth connection was admitted before a slot was free", wantedLimit+1)
		default:
		}

		accepted[0].Close()
		synctest.Wait()
		select {
		case got := <-next:
			if got.err != nil {
				t.Fatal(got.err)
			}
			defer got.conn.Close()
		default:
			t.Fatal("the queued connection did not take the released slot")
		}

		go accept()
		synctest.Wait()
		listener.Close()
		synctest.Wait()
		select {
		case got := <-next:
			if got.conn != nil {
				got.conn.Close()
			}
			if !errors.Is(got.err, net.ErrClosed) {
				t.Fatalf("Accept returned %v after listener Close, want net.ErrClosed", got.err)
			}
		default:
			t.Fatal("Close left a queued Accept blocked")
		}
	})
}

// A logical connection exercises the admission limit without opening 1024
// socket descriptors in one test process.
type pipeListener struct{}

func (pipeListener) Accept() (net.Conn, error) {
	conn, peer := net.Pipe()
	peer.Close()
	return conn, nil
}

func (pipeListener) Close() error   { return nil }
func (pipeListener) Addr() net.Addr { return &net.TCPAddr{} }
