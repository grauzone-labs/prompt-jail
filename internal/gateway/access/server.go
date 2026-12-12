package access

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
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

// Config is the complete access configuration supplied at startup or reload.
type Config struct {
	EndpointConfig
	Policy
}

// EndpointConfig describes addresses and ports fixed for a listener's life.
type EndpointConfig struct {
	Listen            netip.AddrPort `json:"listen"`
	AgentContainer    netip.Addr     `json:"agent_container"`
	UserFacingSSHPort uint16         `json:"user_facing_ssh_port"`
}

// Policy describes the settings that can change while access runs.
// Routes maps exact host names to agent container ports.
type Policy struct {
	UserFacingSSH bool              `json:"user_facing_ssh"`
	Token         string            `json:"token"`
	Routes        map[string]uint16 `json:"routes"`
}

// Server serves the reverse proxy and user-facing SSH under one policy.
type Server struct {
	endpoints   EndpointConfig
	history     *RouteHistory
	agentDialer net.Dialer
	listener    net.Listener
	http        *http.Server
	done        chan struct{}
	err         error // published by closing done

	mu     sync.Mutex
	policy compiledPolicy
	active map[*http.Request]activeRequest
	closed bool
}

// normalized expresses IPv4-mapped addresses in the same form as IPv4 so
// that address comparisons during validation and reload agree.
func (c EndpointConfig) normalized() EndpointConfig {
	c.Listen = netip.AddrPortFrom(c.Listen.Addr().Unmap(), c.Listen.Port())
	c.AgentContainer = c.AgentContainer.Unmap()
	return c
}

type compiledPolicy struct {
	// Each policy owns its connection pool. A late response from an old
	// route cannot put its connection into the replacement policy's pool.
	transport     *http.Transport
	token         [sha256.Size]byte
	routes        map[string]route
	userFacingSSH route
}

// routeFor keeps the reserved CONNECT authority separate from tool names.
func (p compiledPolicy) routeFor(host string) route {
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
type forwardPeerAddressKey struct{}

// Reservations supplies the gateway's fixed network mode decision and
// the addresses and ports already claimed by egress.
type Reservations interface {
	PermitsInbound() bool
	ReservesAddress(netip.Addr) bool
	ReservesPort(uint16) bool
}

// Start opens a concrete address on the gateway's workstation-facing
// interface. The backend must keep that interface unreachable from the agent
// container. Start requires the gateway's reservations and refuses to open
// either service when the network mode disables inbound access.
// Pass the same non-nil history for every listener in this gateway process.
func Start(config Config, reserved Reservations, history *RouteHistory) (*Server, error) {
	if reserved == nil || !reserved.PermitsInbound() {
		return nil, errors.New("inbound access requires gateway reservations in allowlist or full mode")
	}
	s, err := newServer(config, history)
	if err != nil {
		return nil, err
	}
	const reservationMessage = " cannot use a gateway egress address or a workstation service address. Choose an address outside those reservations and any enabled tailnet ranges"
	if reserved.ReservesAddress(s.endpoints.Listen.Addr()) {
		return nil, errors.New("listen" + reservationMessage)
	}
	if reserved.ReservesAddress(s.endpoints.AgentContainer) {
		return nil, errors.New("agent_container" + reservationMessage)
	}
	listener, err := listenForAccess(s.endpoints.Listen, reserved)
	if err != nil {
		return nil, fmt.Errorf("cannot listen for inbound access: %w", err)
	}
	// Only claim names once the listener has successfully bound.
	if err := history.bind(s.endpoints.AgentContainer, s.policy.routes); err != nil {
		listener.Close()
		return nil, err
	}
	s.listener = limitConnections(listener, s.endpoints.AgentContainer)
	go func() {
		err := s.http.Serve(s.listener)
		// Serialize termination with Update. Once Done is observable, even
		// a caller that has not run Close cannot bind any more names.
		s.mu.Lock()
		defer s.mu.Unlock()
		s.closed = true
		if !errors.Is(err, http.ErrServerClosed) {
			s.err = err
		}
		close(s.done)
	}()
	return s, nil
}

func listenForAccess(address netip.AddrPort, reserved Reservations) (*net.TCPListener, error) {
	if reserved.ReservesPort(address.Port()) {
		return nil, errors.New("the listen port is reserved for egress. Choose a separate port for inbound access")
	}
	for {
		listener, err := net.ListenTCP("tcp", net.TCPAddrFromAddrPort(address))
		if err != nil {
			return nil, err
		}
		if !reserved.ReservesPort(listener.Addr().(*net.TCPAddr).AddrPort().Port()) {
			return listener, nil
		}
		// With port zero the system can pick an egress port on this
		// different IP. Hold it until the system chooses another one.
		defer listener.Close()
	}
}

// newServer validates the complete file before Start opens a listener.
func newServer(config Config, history *RouteHistory) (*Server, error) {
	if history == nil {
		return nil, errors.New("inbound access requires the gateway's route history")
	}
	endpoints := config.EndpointConfig.normalized()
	if !validAddress(endpoints.Listen.Addr()) {
		return nil, errors.New("listen needs a loopback or unicast IP address, without a zone or link-local address")
	}
	if !validAddress(endpoints.AgentContainer) {
		return nil, errors.New("agent_container needs a loopback or unicast IP address, without a zone or link-local address")
	}
	if endpoints.Listen.Addr() == endpoints.AgentContainer {
		return nil, errors.New("listen and agent_container need different IP addresses")
	}
	s := &Server{
		endpoints:   endpoints,
		history:     history,
		agentDialer: net.Dialer{Timeout: dialTimeout},
		active:      make(map[*http.Request]activeRequest),
		done:        make(chan struct{}),
	}
	policy, err := s.compilePolicy(config.Policy)
	if err != nil {
		return nil, err
	}
	s.policy = policy
	s.http = &http.Server{
		Handler:                      http.HandlerFunc(s.serveHTTP),
		ReadHeaderTimeout:            headerTimeout,
		IdleTimeout:                  time.Minute,
		MaxHeaderBytes:               64 << 10,
		DisableGeneralOptionsHandler: true,
		ErrorLog:                     quietHTTPLog,
		BaseContext: func(listener net.Listener) context.Context {
			// Only the workstation listener forwards the peer address.
			return context.WithValue(context.Background(), forwardPeerAddressKey{}, listener == s.listener)
		},
		ConnContext: func(ctx context.Context, conn net.Conn) context.Context {
			return context.WithValue(ctx, accessConnKey{}, conn)
		},
	}
	return s, nil
}

// validAddress accepts concrete unicast addresses that need no zone.
func validAddress(address netip.Addr) bool {
	return address.Zone() == "" && (address.IsGlobalUnicast() || address.IsLoopback())
}

// Address returns the listener address, including an assigned port.
func (s *Server) Address() netip.AddrPort {
	return s.listener.Addr().(*net.TCPAddr).AddrPort()
}

// Done closes when the listener stops serving. From that point, Update
// rejects otherwise valid policies with net.ErrClosed, even before Close.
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
	s.policy.transport.CloseIdleConnections()
}

var (
	tokenPattern  = regexp.MustCompile(`^[A-Za-z0-9_-]{32,256}$`)
	possibleToken = regexp.MustCompile(`[A-Za-z0-9_-]{32,}`)
	quietHTTPLog  = log.New(io.Discard, "", 0)
)

// diagnosticHost masks any run that could contain an access token, even
// inside a longer label. This covers both tokens during a rejected rotation
// without keeping the active token in plaintext or relying on letter case.
func diagnosticHost(host string) string {
	return possibleToken.ReplaceAllString(host, "<possible access token>")
}

// Update applies a complete access policy, leaving the previous policy in
// place if validation fails. A tool name cannot move to another destination.
// Removing a route or rotating the token closes affected connections.
func (s *Server) Update(config Config) error {
	endpoints := config.EndpointConfig.normalized()
	var changed []string
	if endpoints.Listen != s.endpoints.Listen {
		changed = append(changed, "listen")
	}
	if endpoints.AgentContainer != s.endpoints.AgentContainer {
		changed = append(changed, "agent_container")
	}
	if endpoints.UserFacingSSHPort != s.endpoints.UserFacingSSHPort {
		changed = append(changed, "user_facing_ssh_port")
	}
	if len(changed) != 0 {
		return fmt.Errorf("cannot change %s while the workstation listener is open. Restart the gateway to apply the change", strings.Join(changed, ", "))
	}
	next, err := s.compilePolicy(config.Policy)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return net.ErrClosed
	}
	if err := s.history.bind(s.endpoints.AgentContainer, next.routes); err != nil {
		return err
	}
	for _, request := range s.active {
		if next.token != s.policy.token || next.routeFor(request.host).port != s.policy.routeFor(request.host).port {
			request.cancel()
			request.conn.Close()
		}
	}
	// In-flight requests for retained routes may finish on the old pool.
	s.policy.transport.CloseIdleConnections()
	s.policy = next
	return nil
}

// toolHostName restricts routes and sign-in challenges to the same loopback
// names. Browsers send fetch metadata on potentially trustworthy origins.
func toolHostName(host string) (string, error) {
	name, err := hostname.Normalize(host)
	if err != nil {
		return "", fmt.Errorf("has an invalid host name: it %w", err)
	}
	if !strings.HasSuffix(name, ".localhost") {
		return "", errors.New("needs a host name under .localhost")
	}
	return name, nil
}

func (s *Server) compilePolicy(settings Policy) (compiledPolicy, error) {
	if settings.Token == "" {
		return compiledPolicy{}, errors.New("the token field is required in the access configuration")
	}
	if !tokenPattern.MatchString(settings.Token) {
		return compiledPolicy{}, errors.New("the token field must have 32 to 256 URL-safe letters, digits, hyphens or underscores")
	}
	next := compiledPolicy{
		transport: &http.Transport{
			DialContext:            s.dialHTTP,
			MaxIdleConns:           32,
			IdleConnTimeout:        time.Minute,
			ResponseHeaderTimeout:  headerTimeout,
			MaxResponseHeaderBytes: 64 << 10,
		},
		token:  sha256.Sum256([]byte(settings.Token)),
		routes: make(map[string]route, len(settings.Routes)),
	}
	routeNames := make(map[string]string, len(settings.Routes))
	for _, host := range slices.Sorted(maps.Keys(settings.Routes)) {
		port := settings.Routes[host]
		routeName := diagnosticHost(host)
		name, err := toolHostName(host)
		if err != nil {
			return compiledPolicy{}, fmt.Errorf("access route %q %w", routeName, err)
		}
		if port == 0 {
			return compiledPolicy{}, fmt.Errorf("access route %q needs a nonzero port", routeName)
		}
		if port == s.endpoints.UserFacingSSHPort {
			return compiledPolicy{}, fmt.Errorf("access route %q needs a different port from user_facing_ssh_port", routeName)
		}
		if previous, present := routeNames[name]; present {
			return compiledPolicy{}, fmt.Errorf("access routes %q and %q name the same host after ignoring case and a trailing dot", previous, routeName)
		}
		routeNames[name] = routeName
		next.routes[name] = route{port, next.proxy(s.endpoints.AgentContainer, port)}
	}
	if settings.UserFacingSSH {
		if s.endpoints.UserFacingSSHPort == 0 {
			return compiledPolicy{}, errors.New("set user_facing_ssh_port to enable user-facing SSH. If the workstation listener is already open, restart the gateway to apply the port setting")
		}
		next.userFacingSSH = route{s.endpoints.UserFacingSSHPort, http.HandlerFunc(s.serveUserFacingSSH)}
	}
	return next, nil
}

// ServePrivateListener applies the workstation listener's access policy to
// another private listener. Close stops all listeners and active requests.
// An accept failure here leaves the workstation listener running.
func (s *Server) ServePrivateListener(listener net.Listener) {
	s.http.Serve(limitConnections(listener, s.endpoints.AgentContainer))
}
