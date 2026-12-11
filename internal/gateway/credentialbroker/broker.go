// Package credentialbroker serves Git over an explicit gateway endpoint and
// holds brokered secrets received over the management channel.
package credentialbroker

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"sync"
	"time"

	"golang.org/x/net/netutil"
)

// Providers is a validated set of connected Git providers. Its configuration
// contains no tokens.
type Providers struct {
	byID    map[string]Provider
	byScope map[scope]Provider
}

// NewProviders validates the configured provider identities and scopes.
func NewProviders(entries []Provider) (*Providers, error) {
	if len(entries) == 0 {
		return nil, errors.New("configure at least one Git provider")
	}
	p := &Providers{byID: make(map[string]Provider), byScope: make(map[scope]Provider)}
	for i, entry := range entries {
		provider, err := entry.normalize()
		if err != nil {
			return nil, fmt.Errorf("Git provider %d: %w", i+1, err)
		}
		key := scope{provider.Host, provider.Organisation}
		if _, ok := p.byID[provider.ID]; ok {
			return nil, fmt.Errorf("Git provider %d uses a duplicate ID", i+1)
		}
		if _, ok := p.byScope[key]; ok {
			return nil, fmt.Errorf("Git provider %d uses a duplicate scope", i+1)
		}
		p.byID[provider.ID] = provider
		p.byScope[key] = provider
	}
	for key := range p.byScope {
		if _, ok := p.byScope[scope{host: key.host}]; key.organisation != "" && ok {
			return nil, errors.New("a Git provider host cannot have both host-wide and organisation scopes")
		}
	}
	return p, nil
}

// Hosts reports the host names to enable for the broker in the gateway's
// outbound connection code.
func (p *Providers) Hosts() []string {
	var hosts []string
	for key := range p.byScope {
		hosts = append(hosts, key.host)
	}
	slices.Sort(hosts)
	return slices.Compact(hosts)
}

func (p *Providers) matching(key scope) (Provider, bool) {
	if provider, ok := p.byScope[key]; ok {
		return provider, true
	}
	provider, ok := p.byScope[scope{host: key.host}]
	return provider, ok
}

// Config supplies the broker's trusted configuration. Reach connects only
// to the given provider host on port 443. Use gateway.Gateway.ReachGitHost.
type Config struct {
	Providers *Providers
	Addresses []netip.Addr
	Port      uint16
	Socket    string
	Audit     io.Writer
	Reach     func(context.Context, string) (net.Conn, error)
	// RootCAs verifies provider certificates. Nil uses the system trust store.
	RootCAs *x509.CertPool
}

// Broker owns the Git and management listeners and holds tokens in memory
// for this run of the gateway.
type Broker struct {
	providers *Providers
	endpoints []netip.AddrPort
	transport *http.Transport
	git       *http.Server
	manage    *http.Server
	listeners []net.Listener
	running   sync.WaitGroup
	failed    chan struct{}
	failOnce  sync.Once
	closeOnce sync.Once
	err       error
	cancel    context.CancelFunc
	unlock    func()

	mu     sync.RWMutex
	tokens map[string]string

	auditMu sync.Mutex
	audit   *json.Encoder
}

// Start opens the Git listeners and a separate, local management socket.
// The caller closes the broker and owns the audit writer.
func Start(cfg Config) (*Broker, error) {
	if cfg.Providers == nil || len(cfg.Addresses) == 0 || cfg.Reach == nil || cfg.Audit == nil {
		return nil, errors.New("the credential broker needs providers, listen addresses, outbound access and an audit writer")
	}
	ctx, cancel := context.WithCancel(context.Background())
	b := &Broker{
		providers: cfg.Providers, tokens: make(map[string]string),
		audit: json.NewEncoder(cfg.Audit), failed: make(chan struct{}), cancel: cancel,
		transport: &http.Transport{
			DialContext: func(ctx context.Context, _, address string) (net.Conn, error) {
				host, port, err := net.SplitHostPort(address)
				if err != nil || port != "443" {
					return nil, errors.New("invalid Git provider address")
				}
				return cfg.Reach(ctx, host)
			},
			TLSClientConfig:        &tls.Config{RootCAs: cfg.RootCAs, MinVersion: tls.VersionTLS12},
			TLSHandshakeTimeout:    10 * time.Second,
			ResponseHeaderTimeout:  time.Minute,
			MaxResponseHeaderBytes: 64 << 10,
			DisableKeepAlives:      true,
		},
	}
	b.git = brokerServer(ctx, b.serveGit, gitRequestTimeout)
	b.manage = brokerServer(ctx, b.serveManagement, 10*time.Second)
	if err := b.bind(cfg); err != nil {
		b.Close()
		return nil, err
	}
	for i, listener := range b.listeners {
		server := b.git
		if i == len(b.listeners)-1 {
			server = b.manage
		}
		b.running.Go(func() {
			if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
				b.fail(errors.New("a credential broker listener stopped"))
			}
		})
	}
	return b, nil
}

func (b *Broker) bind(cfg Config) error {
	for _, address := range cfg.Addresses {
		at := netip.AddrPortFrom(address, cfg.Port)
		if !address.IsValid() || address.IsUnspecified() || address.IsMulticast() {
			return errors.New("the Git endpoint needs a specific listen address")
		}
		listener, err := net.ListenTCP("tcp", net.TCPAddrFromAddrPort(at))
		if err != nil {
			return fmt.Errorf("cannot listen for Git on %s: %w", at, err)
		}
		b.endpoints = append(b.endpoints, listener.Addr().(*net.TCPAddr).AddrPort())
		b.listeners = append(b.listeners, netutil.LimitListener(listener, 128))
	}

	socket, unlock, err := listenManagement(cfg.Socket)
	if err != nil {
		return err
	}
	b.unlock = unlock
	b.listeners = append(b.listeners, netutil.LimitListener(socket, 16))
	return nil
}

func brokerServer(ctx context.Context, handler http.HandlerFunc, timeout time.Duration) *http.Server {
	return &http.Server{
		BaseContext:       func(net.Listener) context.Context { return ctx },
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       timeout,
		WriteTimeout:      timeout,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    64 << 10,
		// Parser and handler diagnostics can contain peer-supplied data.
		ErrorLog: discardHTTPLog,
	}
}

func (b *Broker) Endpoints() []netip.AddrPort { return slices.Clone(b.endpoints) }

// Failed closes if a broker listener stops unexpectedly. Err gives the reason.
func (b *Broker) Failed() <-chan struct{} { return b.failed }

// Err returns the broker failure after Failed closes.
func (b *Broker) Err() error { return b.err }

func (b *Broker) fail(err error) {
	b.failOnce.Do(func() {
		b.err = err
		close(b.failed)
	})
}

// Close ends the broker's requests and discards all held tokens.
func (b *Broker) Close() {
	b.closeOnce.Do(func() {
		b.cancel()
		b.git.Close()
		b.manage.Close()
		for _, listener := range b.listeners {
			listener.Close()
		}
		b.running.Wait()
		b.transport.CloseIdleConnections()
		b.mu.Lock()
		clear(b.tokens)
		b.mu.Unlock()
		if b.unlock != nil {
			b.unlock()
		}
	})
}
