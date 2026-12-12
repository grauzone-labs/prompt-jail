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
	"time"
)

// proxy routes web requests to one configured agent container service.
func (p *compiledPolicy) proxy(agentContainer netip.Addr, port uint16) http.Handler {
	target := &url.URL{Scheme: "http", Host: netip.AddrPortFrom(agentContainer, port).String()}
	proxy := &httputil.ReverseProxy{
		Transport: p.transport,
		ErrorLog:  quietHTTPLog,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			var timeout net.Error
			if errors.As(err, &timeout) && timeout.Timeout() {
				accessError(w, "The gateway timed out while connecting to the service or waiting for its response headers.", http.StatusBadGateway)
				return
			}
			accessError(w, "The gateway could not reach the service in the agent container.", http.StatusBadGateway)
		},
		ModifyResponse: func(response *http.Response) error {
			// The reverse proxy clears pending headers after a 1xx response.
			// Set the policy here so it applies to the final tool response.
			response.Header.Set("Cache-Control", "no-store")
			// Only the gateway can issue an HTTP authentication challenge.
			response.Header.Del("WWW-Authenticate")
			response.Header.Set("X-DNS-Prefetch-Control", "off")
			removeBrowserReporting(response.Header)
			// Keep the tool's own policy. Bound the workstation browser's
			// requests while allowing tool scripts and same-origin WebSockets.
			// Service worker registration requires an HTTP(S) script URL.
			// Dedicated and shared workers can still start from blob URLs.
			response.Header.Add("Content-Security-Policy", "default-src 'self'; worker-src blob:; "+
				"script-src 'self' 'unsafe-inline' 'unsafe-eval' blob:; style-src 'self' 'unsafe-inline'; "+
				"img-src 'self' data: blob:; font-src 'self' data:; media-src 'self' blob:; "+
				"connect-src 'self' ws://"+response.Request.Host+"; "+
				"form-action 'self'; frame-ancestors 'self'; base-uri 'self'; object-src 'none'; webrtc 'block'")
			return nil
		},
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.Host = r.In.Host
			r.Out.Header.Del("Authorization")
			r.Out.Header.Del("Proxy-Authorization")
			r.Out.Trailer = nil
			r.SetXForwarded()
			// A tool does not need the tailnet peer's address.
			if conn, ok := r.In.Context().Value(accessConnKey{}).(*limitedConn); ok && conn.tailnet {
				r.Out.Header.Del("X-Forwarded-For")
			}
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxy.ServeHTTP(toolResponseWriter{ResponseWriter: w}, r)
	})
}

// A tool must not choose where the workstation browser sends reports.
// CSP headers can contain several comma-separated policies. Keep each
// policy separate so its restrictions still apply independently.
func removeBrowserReporting(header http.Header) {
	header.Del("Reporting-Endpoints")
	header.Del("Report-To")
	header.Del("NEL")
	header.Del("Content-Security-Policy-Report-Only")
	const csp = "Content-Security-Policy"
	values := header.Values(csp)
	header.Del(csp)
	for _, value := range values {
		var policies []string
		for policy := range strings.SplitSeq(value, ",") {
			var kept []string
			for directive := range strings.SplitSeq(policy, ";") {
				fields := strings.Fields(directive)
				if len(fields) == 0 || strings.EqualFold(fields[0], "report-uri") || strings.EqualFold(fields[0], "report-to") {
					continue
				}
				kept = append(kept, strings.Trim(directive, " \t"))
			}
			if len(kept) != 0 {
				policies = append(policies, strings.Join(kept, "; "))
			}
		}
		if len(policies) != 0 {
			header.Add(csp, strings.Join(policies, ", "))
		}
	}
}

// ReverseProxy forwards informational responses before ModifyResponse.
// Drop Early Hints to stop preloads and filter other interim headers.
type toolResponseWriter struct{ http.ResponseWriter }

func (w toolResponseWriter) WriteHeader(status int) {
	if status == http.StatusEarlyHints {
		return
	}
	if status < 200 {
		removeBrowserReporting(w.Header())
	}
	w.ResponseWriter.WriteHeader(status)
}

// Unwrap lets the HTTP response controller flush and hand off upgrades.
func (w toolResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// accessError keeps refusals out of caches and releases the connection even
// if the client announces a body and never sends it.
func accessError(w http.ResponseWriter, message string, status int) {
	// net/http may try to drain the rest of the body before writing the
	// response or reusing the connection. Stop waiting for unwanted bytes.
	_ = http.NewResponseController(w).SetReadDeadline(time.Now())
	// Errors share the tool's origin. Keep tool pages from embedding or
	// scripting an error document that lacks the tool response policy.
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox; frame-ancestors 'none'; form-action 'none'; base-uri 'none'")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "close")
	http.Error(w, message, status)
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
	host, err := routeHost(r)
	if err != nil {
		accessError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if r.Method != http.MethodConnect && serviceWorkerScript(r.Header) {
		accessError(w, "Service workers are disabled for tool pages. Use the tool without a service worker.", http.StatusForbidden)
		return
	}
	if !sameBrowserOrigin(r) {
		accessError(w, "Cross-origin tool requests are refused. Open the tool's address directly in your browser.", http.StatusForbidden)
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
		accessError(w, "Inbound access is closed.", http.StatusServiceUnavailable)
		return
	}
	if !basic || user != authUser || len(credentials) != 1 ||
		subtle.ConstantTimeCompare(digest[:], s.policy.token[:]) != 1 {
		s.mu.Unlock()
		w.Header().Set(challengeHeader, `Basic realm="prompt-jail"`)
		accessError(w, "Sign in with the user name "+authUser+" and the per-sandbox access token.", unauthorized)
		return
	}
	target := s.policy.routeFor(host)
	if target.port == 0 {
		s.mu.Unlock()
		message := "No tool route is configured for " + host + ". Check the routes field of the access configuration."
		if host == userFacingSSHAuthority {
			message = "User-facing SSH is off for this sandbox. Check user_facing_ssh and user_facing_ssh_port in the access configuration."
		}
		accessError(w, message, http.StatusNotFound)
		return
	}
	transport := s.policy.transport
	ctx, cancel := context.WithCancel(r.Context())
	s.active[r] = activeRequest{host, r.Context().Value(accessConnKey{}).(net.Conn), cancel}
	s.mu.Unlock()

	defer func() {
		cancel()
		s.mu.Lock()
		delete(s.active, r)
		retired := s.closed || transport != s.policy.transport
		s.mu.Unlock()
		// An admitted request may have started its upstream dial after
		// Update or Close drained the pool. Leave no idle connection behind.
		if retired {
			transport.CloseIdleConnections()
		}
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
		return "", errors.New("Use HTTP CONNECT to prompt-jail-ssh:22 without a request body for user-facing SSH.")
	}
	if !strings.HasPrefix(r.RequestURI, "/") || r.URL.Host != "" {
		return "", errors.New("Send an HTTP request directly to the configured tool host name.")
	}
	host := r.Host
	if strings.Contains(host, ":") {
		var port string
		var err error
		host, port, err = net.SplitHostPort(host)
		if err != nil || strings.HasPrefix(r.Host, "[") {
			return "", errors.New("Use the configured tool's .localhost host name in the Host header, with the published access port if needed.")
		}
		if value, err := strconv.ParseUint(port, 10, 16); err != nil || value == 0 {
			return "", errors.New("The Host header has an invalid port. Use the published access port.")
		}
	}
	name, err := toolHostName(host)
	if err != nil {
		return "", errors.New("Open the tool using its configured .localhost host name and the published access port.")
	}
	return name, nil
}

// A service worker could answer later navigations without contacting the
// gateway. Refuse its script fetch on either browser signal, before the
// proxy processes headers. The URL alone cannot distinguish a worker.
func serviceWorkerScript(header http.Header) bool {
	if len(header.Values("Service-Worker")) != 0 {
		return true
	}
	for _, value := range header.Values("Sec-Fetch-Dest") {
		for dest := range strings.SplitSeq(value, ",") {
			if strings.EqualFold(strings.TrimSpace(dest), "serviceworker") {
				return true
			}
		}
	}
	return false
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
