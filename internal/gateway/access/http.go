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
// upstream. Request and response headers have a nominal 64 KiB limit.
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
	"time"

	"github.com/grauzone-labs/prompt-jail/internal/gateway"
	"golang.org/x/net/netutil"
)

const (
	maxConnections = 512
	headerTimeout  = 10 * time.Second
	dialTimeout    = 10 * time.Second
	authUser       = "prompt-jail"
)

// Config describes the inbound access listener and its current policy.
// The routes map contains agent container ports keyed by exact host name.
type Config struct {
	Listen            netip.AddrPort    `json:"listen"`
	AgentContainer    netip.Addr        `json:"agent_container"`
	UserFacingSSHPort uint16            `json:"user_facing_ssh_port"`
	UserFacingSSH     bool              `json:"user_facing_ssh"`
	Token             string            `json:"token"`
	Routes            map[string]uint16 `json:"routes"`
}

// Server serves the reverse proxy and user-facing SSH on one listener.
type Server struct {
	listen            netip.AddrPort
	agentContainer    netip.Addr
	userFacingSSHPort uint16
	listener          net.Listener
	http              *http.Server
	transport         *http.Transport
	done              chan struct{}
	err               error // published by closing done

	mu     sync.Mutex
	policy policy
	active map[*http.Request]activeRequest
	closed bool
}

type policy struct {
	token  [sha256.Size]byte
	routes map[string]route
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
// interface. The backend keeps that interface unreachable from the agent
// container.
func Start(config Config) (*Server, error) {
	listen := config.Listen.Addr().Unmap()
	agentContainer := config.AgentContainer.Unmap()
	if !validAddress(listen) || !validAddress(agentContainer) || listen == agentContainer {
		return nil, errors.New("inbound access needs distinct concrete listener and agent container addresses")
	}
	s := &Server{
		listen:            netip.AddrPortFrom(listen, config.Listen.Port()),
		agentContainer:    agentContainer,
		userFacingSSHPort: config.UserFacingSSHPort,
		active:            make(map[*http.Request]activeRequest),
		done:              make(chan struct{}),
	}
	s.transport = &http.Transport{
		DialContext:            s.dialHTTP,
		MaxIdleConns:           32,
		IdleConnTimeout:        time.Minute,
		ResponseHeaderTimeout:  headerTimeout,
		MaxResponseHeaderBytes: 64 << 10,
	}
	if err := s.Update(config); err != nil {
		return nil, err
	}
	listener, err := net.ListenTCP("tcp", net.TCPAddrFromAddrPort(s.listen))
	if err != nil {
		return nil, fmt.Errorf("cannot listen for inbound access: %w", err)
	}
	s.listener = netutil.LimitListener(listener, maxConnections)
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
	if netip.AddrPortFrom(config.Listen.Addr().Unmap(), config.Listen.Port()) != s.listen ||
		config.AgentContainer.Unmap() != s.agentContainer || config.UserFacingSSHPort != s.userFacingSSHPort {
		return errors.New("the listener, agent container address and user-facing SSH port can change only at startup")
	}
	if !tokenPattern.MatchString(config.Token) {
		return errors.New("the access token must have 32 to 256 URL-safe letters, digits, hyphens or underscores")
	}
	next := policy{
		token:  sha256.Sum256([]byte(config.Token)),
		routes: make(map[string]route, len(config.Routes)+1),
	}
	for host, port := range config.Routes {
		name, err := gateway.NormalizeHostName(host)
		if err != nil || port == 0 {
			return fmt.Errorf("access route %q needs a host name and a nonzero port", host)
		}
		if _, present := next.routes[name]; present {
			return fmt.Errorf("access route %q names a host already configured", host)
		}
		next.routes[name] = route{port, s.proxy(port)}
	}
	if config.UserFacingSSH {
		if s.userFacingSSHPort == 0 {
			return errors.New("configure the agent container port before enabling user-facing SSH")
		}
		next.routes[userFacingSSHAuthority] = route{s.userFacingSSHPort, http.HandlerFunc(s.serveUserFacingSSH)}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return net.ErrClosed
	}
	for _, request := range s.active {
		if next.token != s.policy.token || next.routes[request.host].port != s.policy.routes[request.host].port {
			request.cancel()
			request.conn.Close()
		}
	}
	s.policy = next
	return nil
}

func (s *Server) proxy(port uint16) *httputil.ReverseProxy {
	target := &url.URL{Scheme: "http", Host: netip.AddrPortFrom(s.agentContainer, port).String()}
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
			r.Out.Header.Del("Authorization")
			r.Out.Trailer = nil
			r.SetXForwarded()
		},
	}
}

func (s *Server) dialHTTP(ctx context.Context, network, address string) (net.Conn, error) {
	target, err := netip.ParseAddrPort(address)
	if err != nil || network != "tcp" || target.Addr() != s.agentContainer {
		return nil, errors.New("inbound access can only dial the agent container")
	}
	return dialAgentContainer(ctx, target)
}

func dialAgentContainer(ctx context.Context, target netip.AddrPort) (net.Conn, error) {
	dialer := net.Dialer{Timeout: dialTimeout}
	return dialer.DialContext(ctx, "tcp", target.String())
}

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	host, err := routeHost(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !sameBrowserOrigin(r) {
		http.Error(w, "Cross-origin tool requests are refused.", http.StatusForbidden)
		return
	}
	user, token, basic := r.BasicAuth()
	digest := sha256.Sum256([]byte(token))
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		http.Error(w, "Inbound access is closed.", http.StatusServiceUnavailable)
		return
	}
	if !basic || user != authUser || len(r.Header.Values("Authorization")) != 1 ||
		subtle.ConstantTimeCompare(digest[:], s.policy.token[:]) != 1 {
		s.mu.Unlock()
		w.Header().Set("WWW-Authenticate", `Basic realm="prompt-jail"`)
		http.Error(w, "The per-sandbox access token is required.", http.StatusUnauthorized)
		return
	}
	target, allowed := s.policy.routes[host]
	if !allowed {
		s.mu.Unlock()
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	s.active[r] = activeRequest{host, r.Context().Value(accessConnKey{}).(net.Conn), cancel}
	s.mu.Unlock()

	defer func() {
		cancel()
		s.mu.Lock()
		delete(s.active, r)
		s.mu.Unlock()
	}()
	target.serve.ServeHTTP(w, r.WithContext(ctx))
}

func routeHost(r *http.Request) (string, error) {
	if r.Method == http.MethodConnect {
		if r.ProtoMajor == 1 && r.RequestURI == userFacingSSHAuthority && r.Host == userFacingSSHAuthority &&
			r.ContentLength == 0 && len(r.TransferEncoding) == 0 {
			return userFacingSSHAuthority, nil
		}
		return "", errors.New("CONNECT is reserved for user-facing SSH")
	}
	if !strings.HasPrefix(r.RequestURI, "/") || r.URL.Host != "" {
		return "", errors.New("use an HTTP request to a configured host name")
	}
	host := r.Host
	if strings.Contains(host, ":") {
		var port string
		var err error
		host, port, err = net.SplitHostPort(host)
		if err != nil || strings.HasPrefix(r.Host, "[") {
			return "", errors.New("the Host header needs a host name and an optional port")
		}
		if value, err := strconv.ParseUint(port, 10, 16); err != nil || value == 0 {
			return "", errors.New("the Host header has an invalid port")
		}
	}
	name, err := gateway.NormalizeHostName(host)
	if err != nil {
		return "", errors.New("the Host header needs a host name")
	}
	return name, nil
}

// Browsers can send cached Basic credentials automatically. Only a
// same-origin page or a user-initiated visit may use them. Non-browser
// clients can supply their credentials without browser metadata.
func sameBrowserOrigin(r *http.Request) bool {
	for _, site := range r.Header.Values("Sec-Fetch-Site") {
		if site != "same-origin" && site != "none" {
			return false
		}
	}
	for _, value := range r.Header.Values("Origin") {
		origin, err := url.Parse(value)
		if err != nil || origin.Scheme != "http" || origin.User != nil ||
			!strings.EqualFold(origin.Host, r.Host) || origin.Path != "" || origin.RawQuery != "" || origin.Fragment != "" {
			return false
		}
	}
	return true
}
