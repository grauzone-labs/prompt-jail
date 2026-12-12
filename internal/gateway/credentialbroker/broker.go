// Package credentialbroker serves Git over an explicit gateway endpoint and
// holds brokered secrets received over the management channel.
package credentialbroker

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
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
	ids     []string
	byScope map[scope]string
}

// NewProviders validates the configured provider identities and scopes.
func NewProviders(entries []Provider) (*Providers, error) {
	if len(entries) == 0 {
		return nil, errors.New("configure at least one Git provider")
	}
	p := &Providers{byScope: make(map[scope]string)}
	seen := make(map[string]struct{}, len(entries))
	for i, entry := range entries {
		provider, err := entry.normalize()
		if err != nil {
			return nil, fmt.Errorf("Git provider %d: %w", i+1, err)
		}
		key := scope{provider.Host, provider.Organisation}
		if _, ok := seen[provider.ID]; ok {
			return nil, fmt.Errorf("Git provider %d uses a duplicate ID", i+1)
		}
		if _, ok := p.byScope[key]; ok {
			return nil, fmt.Errorf("Git provider %d uses a duplicate scope", i+1)
		}
		seen[provider.ID] = struct{}{}
		p.ids = append(p.ids, provider.ID)
		p.byScope[key] = provider.ID
	}
	slices.Sort(p.ids)
	return p, nil
}

func (p *Providers) knows(id string) bool {
	_, found := slices.BinarySearch(p.ids, id)
	return found
}

func (p *Providers) forDestination(destination scope) (string, bool) {
	id, found := p.byScope[destination]
	return id, found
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

// Config supplies the broker's trusted configuration. Reach connects only
// to the given provider host on port 443. Use gateway.Gateway.ReachGitHost.
type Config struct {
	Providers *Providers
	Addresses []netip.Addr
	Port      uint16
	Socket    string
	Audit     *AuditFile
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
	listeners []brokerListener
	running   sync.WaitGroup
	failed    chan struct{}
	failOnce  sync.Once
	closeOnce sync.Once
	err       error
	cancel    context.CancelFunc
	unlock    func()

	mu      sync.RWMutex
	tokens  map[string]*brokerCredential
	results chan auditEvent

	audit             *AuditFile
	connectedRequests *time.Ticker
	refusedRequests   *time.Ticker
}

type brokerListener struct {
	net.Listener
	server *http.Server
}

// Start opens the Git listeners and a separate, local management socket.
// The caller closes the broker and owns the audit writer.
func Start(cfg Config) (*Broker, error) {
	if cfg.Providers == nil || len(cfg.Addresses) == 0 || cfg.Reach == nil || cfg.Audit == nil {
		return nil, errors.New("the credential broker needs providers, listen addresses, outbound access and an audit writer")
	}
	ctx, cancel := context.WithCancel(context.Background())
	b := &Broker{
		providers: cfg.Providers, tokens: make(map[string]*brokerCredential),
		audit: cfg.Audit, failed: make(chan struct{}), cancel: cancel,
		connectedRequests: time.NewTicker(connectedInterval),
		refusedRequests:   time.NewTicker(refusalInterval),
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
	// Limit the backlog to one listener's worth of completed requests.
	// Required credential-use records are synchronous and never queued.
	results := make(chan auditEvent, gitConnectionLimit)
	b.results = results
	b.running.Go(func() {
		for event := range results {
			_ = b.audit.record(event)
		}
	})
	for _, listener := range b.listeners {
		b.running.Go(func() {
			if err := listener.server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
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
		b.addListener(listener, b.git)
	}

	socket, unlock, err := listenManagement(cfg.Socket)
	if err != nil {
		return err
	}
	b.unlock = unlock
	b.addListener(socket, b.manage)
	return nil
}

const gitConnectionLimit = 128

func (b *Broker) addListener(listener net.Listener, server *http.Server) {
	limit := gitConnectionLimit
	if server == b.manage {
		limit = 16
	}
	b.listeners = append(b.listeners, brokerListener{netutil.LimitListener(listener, limit), server})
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

// Endpoints returns the addresses on which the broker serves Git requests.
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

// Close cancels requests and clears the stored authorization buffers.
// Copies in Go's HTTP and TLS stacks can outlive those buffers.
func (b *Broker) Close() {
	b.closeOnce.Do(func() {
		b.cancel()
		b.connectedRequests.Stop()
		b.refusedRequests.Stop()
		b.git.Close()
		b.manage.Close()
		for _, listener := range b.listeners {
			listener.Close()
		}
		b.mu.Lock()
		if b.results != nil {
			close(b.results)
			b.results = nil
		}
		for _, credential := range b.tokens {
			clear(credential.authorization)
		}
		clear(b.tokens)
		b.mu.Unlock()
		b.running.Wait()
		b.transport.CloseIdleConnections()
		if b.unlock != nil {
			b.unlock()
		}
	})
}
