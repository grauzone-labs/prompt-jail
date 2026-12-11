// Package access serves inbound traffic from the workstation to the agent
// container. Its connections use an address configured by the backend and
// are separate from the gateway's DNS-steered egress.
package access

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/netutil"
)

const (
	accessHeader   = "Prompt-Jail-Access"
	maxConnections = 512
	headerTimeout  = 10 * time.Second
	dialTimeout    = 10 * time.Second
)

// Options are the addresses established by the backend at startup.
type Options struct {
	Listen        netip.AddrPort `json:"listen"`
	Agent         netip.Addr     `json:"agent"`
	SSHListenPort uint16         `json:"ssh_listen_port"`
	SSHAgentPort  uint16         `json:"ssh_agent_port"`
}

// Policy is the workstation's current access configuration. A route maps
// one exact host name to a port on the agent container. SSH defaults to off.
type Policy struct {
	Token      string            `json:"token"`
	Routes     map[string]uint16 `json:"routes"`
	SSHEnabled bool              `json:"ssh_enabled"`
}

// Server is the gateway's running inbound access listener.
type Server struct {
	agent     netip.Addr
	listener  net.Listener
	http      *http.Server
	transport *http.Transport
	policy    atomic.Pointer[httpPolicy]
	ctx       context.Context
	cancel    context.CancelFunc
	done      chan struct{}
	err       error // published by closing done

	mu        sync.Mutex // serializes policy changes and shutdown
	sshListen netip.AddrPort
	sshTarget netip.AddrPort
	ssh       *sshRelay
	closed    bool
}

type httpPolicy struct {
	token  [sha256.Size]byte
	routes map[string]*httputil.ReverseProxy
}

// Start serves the initial policy. Listen is a concrete address on the
// gateway's workstation-facing interface. The backend must keep that
// interface unreachable from the agent container.
func Start(options Options, policy Policy) (*Server, error) {
	listen := options.Listen.Addr().Unmap()
	agent := options.Agent.Unmap()
	if !validAddress(listen) || !validAddress(agent) || listen == agent {
		return nil, errors.New("inbound access needs distinct concrete listener and agent container addresses")
	}
	if (options.SSHListenPort == 0) != (options.SSHAgentPort == 0) {
		return nil, errors.New("configure both SSH ports together")
	}
	s := &Server{agent: agent, done: make(chan struct{})}
	s.sshListen = netip.AddrPortFrom(listen, options.SSHListenPort)
	s.sshTarget = netip.AddrPortFrom(agent, options.SSHAgentPort)
	s.transport = &http.Transport{
		DialContext:            s.dialHTTP,
		MaxIdleConns:           32,
		IdleConnTimeout:        time.Minute,
		ResponseHeaderTimeout:  headerTimeout,
		MaxResponseHeaderBytes: 64 << 10,
	}
	address := netip.AddrPortFrom(listen, options.Listen.Port())
	listener, err := net.ListenTCP("tcp", net.TCPAddrFromAddrPort(address))
	if err != nil {
		return nil, fmt.Errorf("cannot listen for inbound access: %w", err)
	}
	if listener.Addr().(*net.TCPAddr).AddrPort().Port() == options.SSHListenPort {
		listener.Close()
		return nil, errors.New("inbound HTTP and SSH need different listener ports")
	}
	if err := s.SetPolicy(policy); err != nil {
		listener.Close()
		return nil, err
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.listener = netutil.LimitListener(listener, maxConnections)
	s.http = &http.Server{
		Handler:                      http.HandlerFunc(s.serveHTTP),
		ReadHeaderTimeout:            headerTimeout,
		IdleTimeout:                  time.Minute,
		MaxHeaderBytes:               64 << 10,
		DisableGeneralOptionsHandler: true,
		ErrorLog:                     quietHTTPLog,
		BaseContext:                  func(net.Listener) context.Context { return s.ctx },
		ConnContext: func(ctx context.Context, conn net.Conn) context.Context {
			return context.WithValue(ctx, accessConnKey{}, conn)
		},
	}
	go func() {
		defer close(s.done)
		if err := s.http.Serve(s.listener); !errors.Is(err, http.ErrServerClosed) {
			s.err = err
		}
	}()
	return s, nil
}

func validAddress(address netip.Addr) bool {
	return address.Zone() == "" && (address.IsGlobalUnicast() || address.IsLoopback())
}

// Address returns the HTTP listener address, including an assigned port.
func (s *Server) Address() netip.AddrPort {
	return s.listener.Addr().(*net.TCPAddr).AddrPort()
}

// Done closes when the HTTP listener stops serving.
func (s *Server) Done() <-chan struct{} { return s.done }

// Err returns the listener's error after Done closes.
func (s *Server) Err() error {
	<-s.done
	return s.err
}

// Close stops the inbound listeners and their connections.
func (s *Server) Close() {
	s.mu.Lock()
	s.closed = true
	if s.ssh != nil {
		s.ssh.close()
		s.ssh = nil
	}
	s.mu.Unlock()
	s.cancel()
	s.http.Close()
	<-s.done
	s.transport.CloseIdleConnections()
}

var (
	tokenPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{32,256}$`)
	hostLabel    = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
	quietHTTPLog = log.New(io.Discard, "", 0)
)

type accessConnKey struct{}

func canonicalHost(name string) (string, bool) {
	name = strings.TrimSuffix(name, ".")
	if len(name) > 253 {
		return "", false
	}
	if _, err := netip.ParseAddr(name); err == nil {
		return "", false
	}
	for label := range strings.SplitSeq(name, ".") {
		if !hostLabel.MatchString(label) {
			return "", false
		}
	}
	return strings.ToLower(name), true
}

// SetPolicy validates a replacement for future HTTP requests and switches
// the SSH relay on or off. A failed update keeps the existing policy.
func (s *Server) SetPolicy(policy Policy) error {
	if !tokenPattern.MatchString(policy.Token) {
		return errors.New("the access token must have 32 to 256 URL-safe letters, digits, hyphens or underscores")
	}
	next := &httpPolicy{
		token:  sha256.Sum256([]byte(policy.Token)),
		routes: make(map[string]*httputil.ReverseProxy, len(policy.Routes)),
	}
	for host, port := range policy.Routes {
		name, valid := canonicalHost(host)
		if !valid || port == 0 {
			return fmt.Errorf("access route %q needs a host name and a nonzero port", host)
		}
		if _, present := next.routes[name]; present {
			return fmt.Errorf("access route %q names a host already configured", host)
		}
		next.routes[name] = s.proxy(port)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return net.ErrClosed
	}
	if err := s.setSSH(policy.SSHEnabled); err != nil {
		return err
	}
	s.policy.Store(next)
	return nil
}

func (s *Server) proxy(port uint16) *httputil.ReverseProxy {
	target := &url.URL{Scheme: "http", Host: netip.AddrPortFrom(s.agent, port).String()}
	return &httputil.ReverseProxy{
		Transport: s.transport,
		ErrorLog:  quietHTTPLog,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "The gateway could not reach the service in the agent container.", http.StatusBadGateway)
		},
		ModifyResponse: func(response *http.Response) error {
			response.Header.Del("Cache-Control")
			return nil
		},
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.Host = r.In.Host
			r.Out.Header.Del(accessHeader)
			r.Out.Trailer = nil
			r.SetXForwarded()
		},
	}
}

func (s *Server) dialHTTP(ctx context.Context, network, address string) (net.Conn, error) {
	target, err := netip.ParseAddrPort(address)
	if err != nil || network != "tcp" || target.Addr() != s.agent {
		return nil, errors.New("inbound access can only dial the agent container")
	}
	dialer := net.Dialer{Timeout: dialTimeout}
	return dialer.DialContext(ctx, "tcp", target.String())
}

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	policy := s.policy.Load()
	tokens := r.Header.Values(accessHeader)
	if len(tokens) != 1 || !validToken(tokens[0], policy.token) {
		http.Error(w, "The per-sandbox access token is required.", http.StatusUnauthorized)
		return
	}
	// Only requests to this listener's own host names go to a service.
	// CONNECT and absolute-form targets belong to forward proxies.
	if r.Method == http.MethodConnect || !strings.HasPrefix(r.RequestURI, "/") || r.URL.Host != "" {
		http.Error(w, "Use an HTTP request to a configured host name.", http.StatusBadRequest)
		return
	}
	host, ok := requestHost(r.Host)
	if proxy := policy.routes[host]; ok && proxy != nil {
		if r.Header.Get("Upgrade") != "" {
			// The HTTP server stops tracking an upgraded connection after
			// handing it to the proxy. Close it when the gateway stops.
			conn := r.Context().Value(accessConnKey{}).(net.Conn)
			stop := context.AfterFunc(s.ctx, func() { conn.Close() })
			defer stop()
		}
		proxy.ServeHTTP(w, r)
		return
	}
	http.NotFound(w, r)
}

func validToken(token string, expected [sha256.Size]byte) bool {
	hash := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(hash[:], expected[:]) == 1
}

func requestHost(authority string) (string, bool) {
	host := authority
	if strings.Contains(authority, ":") {
		var port string
		var err error
		host, port, err = net.SplitHostPort(authority)
		if err != nil || strings.HasPrefix(authority, "[") {
			return "", false
		}
		if value, err := strconv.ParseUint(port, 10, 16); err != nil || value == 0 {
			return "", false
		}
	}
	return canonicalHost(host)
}
