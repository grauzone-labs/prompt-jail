package catalogue

import (
	"context"
	"crypto/ecdsa"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"syscall"
	"time"
)

const (
	maxDownload    = 16 << 20 // 16 MiB for the signed catalogue and its bundle
	headerTimeout  = 5 * time.Second
	requestTimeout = time.Minute
)

// ErrConnection is a connection failure that does not indicate an outage.
var ErrConnection = errors.New("the catalogue connection failed before the server replied")

var errUnavailable = errors.New("catalogue server is unavailable")

func (c client) fetch(ctx context.Context, key *ecdsa.PublicKey) (Revision, error) {
	requestCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodGet, c.server.URL, nil)
	if err != nil {
		return Revision{}, errors.New("catalogue server URL is invalid")
	}
	request.Header.Set("Accept", "application/json")
	transport := c.transport
	if transport == nil {
		transport = newTransport(nil)
	}
	httpClient := http.Client{
		Transport: transport,
		Timeout:   requestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	defer httpClient.CloseIdleConnections()
	// Bound the wait for a connection and headers separately so an offline
	// workstation need not wait for the full download deadline.
	waitForHeaders := time.AfterFunc(headerTimeout, cancel)
	response, err := httpClient.Do(request)
	// A rejection can arrive just as the timer fires. Only classify the
	// timer's cancellation as an outage. Always handle an actual response.
	timedOut := !waitForHeaders.Stop()
	if err != nil {
		return Revision{}, connectionError(err, timedOut)
	}
	defer response.Body.Close()
	if response.StatusCode >= 500 && response.StatusCode < 600 {
		return Revision{}, errUnavailable
	}
	if response.StatusCode != http.StatusOK {
		return Revision{}, fmt.Errorf("catalogue server returned HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxDownload+1))
	if err != nil {
		return Revision{}, errors.New("could not read the complete catalogue response")
	}
	return verifyAndParse(body, key)
}

// Only used before receiving headers. Never include a server URL or
// proxy credentials from a network error in the diagnostic.
func connectionError(err error, timedOut bool) error {
	var certificate *tls.CertificateVerificationError
	if errors.As(err, &certificate) {
		return errors.New("could not verify the TLS certificate for the catalogue connection")
	}
	if errors.Is(err, errUnavailable) || (timedOut && errors.Is(err, context.Canceled)) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) {
		return errUnavailable
	}
	return ErrConnection
}

func newTransport(resolver *net.Resolver) *http.Transport {
	// net/http may let a pending dial outlive the request.
	dialer := net.Dialer{Timeout: headerTimeout, Resolver: resolver}
	return &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		// Mark failed DNS lookups and TCP connections to either the server
		// or its proxy here, before TLS or any HTTP exchange takes place.
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := dialer.DialContext(ctx, network, addr)
			if err != nil {
				return nil, errUnavailable
			}
			return conn, nil
		},
		ForceAttemptHTTP2:      true,
		OnProxyConnectResponse: checkProxyConnection,
	}
}

// This hook sees only the proxy's reply to CONNECT. Treat upstream
// outages as unavailable and leave access denials as errors.
func checkProxyConnection(_ context.Context, _ *url.URL, _ *http.Request, response *http.Response) error {
	switch response.StatusCode {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return errUnavailable
	}
	return nil // Let net/http reject any other unsuccessful CONNECT response.
}

func checkServerURL(serverURL string) error {
	endpoint, err := url.Parse(serverURL)
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.Fragment != "" {
		return errors.New("catalogue server URL must use HTTPS without user information or a fragment")
	}
	return nil
}
