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
	"time"
)

const (
	maxDownload    = 16 << 20 // 16 MiB for the signed catalogue and its bundle
	phaseTimeout   = 5 * time.Second
	requestTimeout = time.Minute
)

// ErrConnection is a connection failure that does not indicate an outage.
var ErrConnection = errors.New("could not complete the exchange with the catalogue server or proxy")

// ErrCertificate means the identity of the server or proxy could not be verified.
var ErrCertificate = errors.New("could not verify the TLS certificate for the catalogue connection")

// ErrUnavailable means no reply arrived and the caller can use the embedded baseline.
var ErrUnavailable = errors.New("could not get a reply from the catalogue server or proxy")

func (c client) fetch(ctx context.Context, key *ecdsa.PublicKey) (Revision, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.server.URL, nil)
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
	response, err := httpClient.Do(request)
	if err != nil {
		return Revision{}, connectionError(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return Revision{}, fmt.Errorf("catalogue server returned HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxDownload+1))
	if err != nil {
		return Revision{}, errors.New("could not read the complete catalogue response")
	}
	return verifyAndParse(body, key)
}

// connectionError reports a failure before headers arrive without exposing
// the server URL or proxy credentials.
func connectionError(err error) error {
	var certificate *tls.CertificateVerificationError
	if errors.As(err, &certificate) {
		return ErrCertificate
	}
	var proxyError proxyStatusError
	if errors.As(err, &proxyError) {
		return proxyError
	}
	var dial *dialError
	if errors.As(err, &dial) {
		return dial
	}
	var network net.Error
	if (errors.As(err, &network) && network.Timeout()) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || isConnectionReset(err) {
		return ErrUnavailable
	}
	return ErrConnection
}

// dialError keeps the cause for errors.Is and errors.As without printing
// the dialled address or any details from the enclosing HTTP request.
type dialError struct{ cause error }

func (e *dialError) Error() string {
	var dns *net.DNSError
	if errors.As(e.cause, &dns) {
		return "hostname lookup failed for the catalogue server or proxy"
	}
	return "could not connect to the catalogue server or proxy"
}

func (e *dialError) Unwrap() error { return e.cause }

func (e *dialError) Is(target error) bool { return target == ErrUnavailable }

func newTransport(resolver *net.Resolver) *http.Transport {
	// net/http may let a pending dial outlive the request.
	dialer := net.Dialer{Timeout: phaseTimeout, Resolver: resolver}
	return &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		// Mark failed DNS lookups and TCP connections to either the server
		// or its proxy here, before TLS or any HTTP exchange takes place.
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := dialer.DialContext(ctx, network, addr)
			if err != nil {
				return nil, &dialError{cause: err}
			}
			return conn, nil
		},
		// Let the transport end the header deadline as soon as it gets
		// the headers. Cancelling the request would also stop the body.
		ResponseHeaderTimeout:  phaseTimeout,
		TLSHandshakeTimeout:    phaseTimeout,
		ForceAttemptHTTP2:      true,
		OnProxyConnectResponse: checkProxyConnection,
	}
}

type proxyStatusError int

func (status proxyStatusError) Error() string {
	return fmt.Sprintf("proxy returned HTTP %d", status)
}

// checkProxyConnection preserves only the status code from a failed CONNECT.
// The proxy controls the reason phrase and may include sensitive details.
func checkProxyConnection(_ context.Context, _ *url.URL, _ *http.Request, response *http.Response) error {
	if response.StatusCode != http.StatusOK {
		return proxyStatusError(response.StatusCode)
	}
	return nil
}

func checkServerURL(serverURL string) error {
	endpoint, err := url.Parse(serverURL)
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.Fragment != "" {
		return errors.New("catalogue server URL must use HTTPS without user information or a fragment")
	}
	return nil
}
