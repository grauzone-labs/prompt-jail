package credentialbroker

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestBrokerHTTPBounds(t *testing.T) {
	dir, socket := managementTestPath(t)
	audit, err := OpenAudit(filepath.Join(dir, "audit.jsonl"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer audit.Close()
	providers, err := NewProviders([]Provider{{ID: "cloud", Kind: github, Host: "github.com", Organisation: "team"}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := Start(Config{
		Providers: providers, Addresses: []netip.Addr{netip.MustParseAddr("127.0.0.1")},
		Socket: socket, Audit: audit,
		Reach: func(context.Context, string) (net.Conn, error) { return nil, net.ErrClosed },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	for _, tc := range []struct {
		name    string
		server  *http.Server
		timeout time.Duration
	}{
		{"Git", b.git, 30 * time.Minute},
		{"management", b.manage, 10 * time.Second},
	} {
		s := tc.server
		if s.ReadTimeout != tc.timeout || s.WriteTimeout != tc.timeout || s.IdleTimeout != 30*time.Second ||
			s.ReadHeaderTimeout != 10*time.Second || s.MaxHeaderBytes != 64<<10 {
			t.Errorf("%s request or header limits changed", tc.name)
		}
	}
	if b.transport.ResponseHeaderTimeout != time.Minute || b.transport.TLSHandshakeTimeout != 10*time.Second {
		t.Error("provider handshake or response timeout changed")
	}
}

func TestGitUserAgentVersionLimit(t *testing.T) {
	version := "git/" + strings.Repeat("1", 40)
	if !gitUserAgent(version) || gitUserAgent(version+"1") {
		t.Error("Git versions must fit in 40 characters")
	}
}

// A connection is always available, so only the broker's limit can block Accept.
type readyListener struct{ net.Listener }

func (readyListener) Accept() (net.Conn, error) {
	conn, peer := net.Pipe()
	peer.Close()
	return conn, nil
}

func TestBrokerConnectionLimits(t *testing.T) {
	for _, tc := range []struct {
		name  string
		limit int
	}{
		{"Git", 128},
		{"management", 16},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := &Broker{git: &http.Server{}, manage: &http.Server{}}
				server := b.git
				if tc.name == "management" {
					server = b.manage
				}
				b.addListener(readyListener{}, server)
				listener := b.listeners[0]
				accepted := make(chan net.Conn, tc.limit+1)
				go func() {
					for range tc.limit + 1 {
						conn, err := listener.Accept()
						if err != nil {
							t.Errorf("accept: %v", err)
							return
						}
						accepted <- conn
					}
				}()
				synctest.Wait()
				if got := len(accepted); got != tc.limit {
					t.Fatalf("accepted %d concurrent connections, want %d", got, tc.limit)
				}
				(<-accepted).Close()
				synctest.Wait()
				if len(accepted) != tc.limit {
					t.Fatal("closing a connection did not free a slot")
				}
				for range tc.limit {
					(<-accepted).Close()
				}
			})
		})
	}
}

func TestGitRequestPacing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &Broker{connectedRequests: time.NewTicker(connectedInterval), refusedRequests: time.NewTicker(refusalInterval)}
		defer b.connectedRequests.Stop()
		defer b.refusedRequests.Stop()
		start := time.Now()
		for range 20 {
			if !b.waitForGitRequest(t.Context(), false) {
				t.Fatal("refusal admission was cancelled")
			}
		}
		if elapsed := time.Since(start); elapsed != time.Second {
			t.Fatalf("20 queued refusals took %v, want one second", elapsed)
		}
		if !b.waitForGitRequest(t.Context(), true) || time.Since(start) != time.Second {
			t.Fatal("refusals used the connected request's slot")
		}
		for range 4 {
			if !b.waitForGitRequest(t.Context(), true) {
				t.Fatal("connected admission was cancelled")
			}
		}
		if elapsed := time.Since(start); elapsed != 2*time.Second {
			t.Fatalf("four more connected requests took %v, want one second", elapsed-time.Second)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if b.waitForGitRequest(ctx, true) {
			t.Fatal("admitted a cancelled request")
		}
	})
}
