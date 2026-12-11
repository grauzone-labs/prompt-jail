// Package access serves inbound traffic from the workstation to the agent
// container. Its connections use an address configured by the backend and
// are separate from the gateway's DNS-steered egress.
//
// One listener serves token-gated requests to configured host names and
// carries user-facing SSH through authenticated CONNECT requests. CONNECT
// relays the SSH bytes without interpreting them. Disabling user-facing
// SSH, changing a route or rotating the token revokes affected connections.
//
// The listener serves up to 512 connections across both protocols. It
// allows 10 seconds to send a request header and 10 seconds to dial an
// upstream. Request and response headers are limited to about 64 KiB,
// including a small parsing allowance in Go's HTTP server.
package access

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/grauzone-labs/prompt-jail/internal/gateway/hostname"
)

const (
	maxConnections = 512
	headerTimeout  = 10 * time.Second
	dialTimeout    = 10 * time.Second
	authUser       = "prompt-jail"
)

// Config is the complete access file supplied at startup or reload.
type Config struct {
	EndpointConfig
	AccessPolicy
}

// EndpointConfig describes addresses and ports fixed for a listener's life.
type EndpointConfig struct {
	Listen            netip.AddrPort `json:"listen"`
	AgentContainer    netip.Addr     `json:"agent_container"`
	UserFacingSSHPort uint16         `json:"user_facing_ssh_port"`
}

// AccessPolicy describes the settings that can change while access runs.
// Routes maps exact host names to agent container ports.
type AccessPolicy struct {
	UserFacingSSH bool              `json:"user_facing_ssh"`
	Token         string            `json:"token"`
	Routes        map[string]uint16 `json:"routes"`
}

// Server serves the reverse proxy and user-facing SSH on one listener.
type Server struct {
	endpoints
	agentDialer net.Dialer
	listener    net.Listener
	http        *http.Server
	transport   *http.Transport
	done        chan struct{}
	err         error // published by closing done

	mu     sync.Mutex
	policy policy
	active map[*http.Request]activeRequest
	closed bool
}

type endpoints struct {
	listen            netip.AddrPort
	agentContainer    netip.Addr
	userFacingSSHPort uint16
}

func (c EndpointConfig) endpoints() endpoints {
	return endpoints{
		listen:            netip.AddrPortFrom(c.Listen.Addr().Unmap(), c.Listen.Port()),
		agentContainer:    c.AgentContainer.Unmap(),
		userFacingSSHPort: c.UserFacingSSHPort,
	}
}

type policy struct {
	token         [sha256.Size]byte
	routes        map[string]route
	userFacingSSH route
}

func (p policy) routeFor(host string) route {
	if host == userFacingSSHAuthority {
		return p.userFacingSSH
	}
	return p.routes[host]
}

type route struct {
	port  uint16
	serve http.Handler
}

type activeRequest struct {
	host   string
	conn   net.Conn
	cancel context.CancelFunc
}

type accessConnKey struct{}

// Start opens a concrete address on the gateway's workstation-facing
// interface. The backend must keep that interface unreachable from the agent
// container.
func Start(config Config) (*Server, error) {
	s, err := newServer(config)
	if err != nil {
		return nil, err
	}
	listener, err := net.ListenTCP("tcp", net.TCPAddrFromAddrPort(s.listen))
	if err != nil {
		return nil, fmt.Errorf("cannot listen for inbound access: %w", err)
	}
	s.listener = limitConnections(listener, s.agentContainer)
	go func() {
		defer close(s.done)
		if err := s.http.Serve(s.listener); !errors.Is(err, http.ErrServerClosed) {
			s.err = err
		}
	}()
	return s, nil
}

func newServer(config Config) (*Server, error) {
	fixed := config.endpoints()
	if !validAddress(fixed.listen.Addr()) {
		return nil, errors.New("listen needs a loopback or unicast IP address, without a zone or link-local address")
	}
	if !validAddress(fixed.agentContainer) {
		return nil, errors.New("agent_container needs a loopback or unicast IP address, without a zone or link-local address")
	}
	if fixed.listen.Addr() == fixed.agentContainer {
		return nil, errors.New("listen and agent_container need different IP addresses")
	}
	s := &Server{
		endpoints:   fixed,
		agentDialer: net.Dialer{Timeout: dialTimeout},
		active:      make(map[*http.Request]activeRequest),
		done:        make(chan struct{}),
	}
	s.transport = &http.Transport{
		DialContext:            s.dialHTTP,
		MaxIdleConns:           32,
		IdleConnTimeout:        time.Minute,
		ResponseHeaderTimeout:  headerTimeout,
		MaxResponseHeaderBytes: 64 << 10,
	}
	if err := s.applyPolicy(config.AccessPolicy); err != nil {
		return nil, err
	}
	s.http = &http.Server{
		Handler:                      http.HandlerFunc(s.serveHTTP),
		ReadHeaderTimeout:            headerTimeout,
		IdleTimeout:                  time.Minute,
		MaxHeaderBytes:               64 << 10,
		DisableGeneralOptionsHandler: true,
		ErrorLog:                     quietHTTPLog,
		ConnContext: func(ctx context.Context, conn net.Conn) context.Context {
			return context.WithValue(ctx, accessConnKey{}, conn)
		},
	}
	return s, nil
}

func validAddress(address netip.Addr) bool {
	return address.Zone() == "" && (address.IsGlobalUnicast() || address.IsLoopback())
}

// Address returns the listener address, including an assigned port.
func (s *Server) Address() netip.AddrPort {
	return s.listener.Addr().(*net.TCPAddr).AddrPort()
}

// Done closes when the listener stops serving.
func (s *Server) Done() <-chan struct{} { return s.done }

// Err returns the listener's error after Done closes.
func (s *Server) Err() error {
	<-s.done
	return s.err
}

// Close stops the listener and its connections, including tunnels and
// upgrades that the HTTP server handed off.
func (s *Server) Close() {
	s.mu.Lock()
	s.closed = true
	for _, request := range s.active {
		request.cancel()
		request.conn.Close()
	}
	s.mu.Unlock()
	s.http.Close()
	<-s.done
	s.transport.CloseIdleConnections()
}

var (
	tokenPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{32,256}$`)
	quietHTTPLog = log.New(io.Discard, "", 0)
)

// Update applies a complete access policy, leaving the previous policy in
// place if validation fails. A change to a token or route that authorized
// an active request closes that connection.
func (s *Server) Update(config Config) error {
	if config.endpoints() != s.endpoints {
		return errors.New("the listener, agent container address and user-facing SSH port can change only at startup")
	}
	return s.applyPolicy(config.AccessPolicy)
}

func (s *Server) applyPolicy(settings AccessPolicy) error {
	if !tokenPattern.MatchString(settings.Token) {
		return errors.New("the access token must have 32 to 256 URL-safe letters, digits, hyphens or underscores")
	}
	next := policy{
		token:  sha256.Sum256([]byte(settings.Token)),
		routes: make(map[string]route, len(settings.Routes)),
	}
	for host, port := range settings.Routes {
		name, err := hostname.Normalize(host)
		if err != nil || !strings.Contains(name, ".") || port == 0 {
			return fmt.Errorf("access route %q needs a host name with at least two labels and a nonzero port", host)
		}
		if _, present := next.routes[name]; present {
			return fmt.Errorf("access route %q names a host already configured", host)
		}
		next.routes[name] = route{port, s.proxy(port)}
	}
	if settings.UserFacingSSH {
		if s.userFacingSSHPort == 0 {
			return errors.New("set user_facing_ssh_port before enabling user_facing_ssh")
		}
		next.userFacingSSH = route{s.userFacingSSHPort, http.HandlerFunc(s.serveUserFacingSSH)}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return net.ErrClosed
	}
	for _, request := range s.active {
		if next.token != s.policy.token || next.routeFor(request.host).port != s.policy.routeFor(request.host).port {
			request.cancel()
			request.conn.Close()
		}
	}
	s.policy = next
	return nil
}
