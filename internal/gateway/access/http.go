package access

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"github.com/grauzone-labs/prompt-jail/internal/gateway/hostname"
)

// proxy routes web requests to one configured agent container service.
func (s *Server) proxy(port uint16) *httputil.ReverseProxy {
	target := &url.URL{Scheme: "http", Host: netip.AddrPortFrom(s.endpoints.AgentContainer, port).String()}
	return &httputil.ReverseProxy{
		Transport: s.transport,
		ErrorLog:  quietHTTPLog,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "The gateway could not reach the service in the agent container.", http.StatusBadGateway)
		},
		ModifyResponse: func(response *http.Response) error {
			response.Header.Del("Cache-Control")
			// Only the gateway can issue an HTTP authentication challenge.
			response.Header.Del("WWW-Authenticate")
			// Keep the tool's own policy. Bound the workstation browser's
			// requests while allowing tool scripts and same-origin WebSockets.
			response.Header.Add("Content-Security-Policy", "default-src 'self'; "+
				"script-src 'self' 'unsafe-inline' 'unsafe-eval' blob:; style-src 'self' 'unsafe-inline'; "+
				"img-src 'self' data: blob:; font-src 'self' data:; media-src 'self' blob:; "+
				"connect-src 'self' ws://"+response.Request.Host+"; "+
				"form-action 'self'; frame-ancestors 'self'; base-uri 'self'; object-src 'none'")
			return nil
		},
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.Host = r.In.Host
			r.Out.Header.Del("Authorization")
			r.Out.Header.Del("Proxy-Authorization")
			r.Out.Trailer = nil
			r.SetXForwarded()
		},
	}
}

// dialHTTP accepts only the pinned numeric address from the HTTP transport.
func (s *Server) dialHTTP(ctx context.Context, network, address string) (net.Conn, error) {
	target, err := netip.ParseAddrPort(address)
	if err != nil || network != "tcp" || target.Addr() != s.endpoints.AgentContainer {
		return nil, errors.New("inbound access can only dial the agent container")
	}
	return s.dialAgentPort(ctx, target.Port())
}

// dialAgentPort builds the destination from the address fixed at startup.
func (s *Server) dialAgentPort(ctx context.Context, port uint16) (net.Conn, error) {
	target := netip.AddrPortFrom(s.endpoints.AgentContainer, port)
	return s.agentDialer.DialContext(ctx, "tcp", target.String())
}

// serveHTTP holds the policy lock from authentication through request
// registration so a live update can revoke every admitted connection.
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
	credentialHeader, challengeHeader, unauthorized := "Authorization", "WWW-Authenticate", http.StatusUnauthorized
	if r.Method == http.MethodConnect {
		credentialHeader, challengeHeader, unauthorized = "Proxy-Authorization", "Proxy-Authenticate", http.StatusProxyAuthRequired
	}
	credentials := r.Header.Values(credentialHeader)
	user, token, basic := (&http.Request{Header: http.Header{"Authorization": credentials}}).BasicAuth()
	digest := sha256.Sum256([]byte(token))
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		http.Error(w, "Inbound access is closed.", http.StatusServiceUnavailable)
		return
	}
	if !basic || user != authUser || len(credentials) != 1 ||
		subtle.ConstantTimeCompare(digest[:], s.policy.token[:]) != 1 {
		s.mu.Unlock()
		w.Header().Set("Connection", "close")
		w.Header().Set(challengeHeader, `Basic realm="prompt-jail"`)
		http.Error(w, "The per-sandbox access token is required.", unauthorized)
		return
	}
	target := s.policy.routeFor(host)
	if target.port == 0 {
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

// routeHost reads a tool name from an origin-form request or selects the
// single CONNECT authority reserved for user-facing SSH.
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
	name, err := hostname.Normalize(host)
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
		// This listener serves plain HTTP. A TLS listener must validate
		// the origin against its own public scheme and address (#13).
		if err != nil || origin.Scheme != "http" || origin.User != nil ||
			!strings.EqualFold(origin.Host, r.Host) || origin.Path != "" || origin.RawQuery != "" || origin.Fragment != "" {
			return false
		}
	}
	return true
}
