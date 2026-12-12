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
	phaseTimeout = 5 * time.Second
	idleTimeout  = time.Minute
	// Allow a 16 MiB response at 1 Mbit/s, including time to connect.
	requestTimeout = 3 * time.Minute
)

// ErrConnection is a connection failure that does not indicate an outage.
var ErrConnection = errors.New("could not finish the request to the catalogue server or proxy")

// ErrCertificate means the identity of the server or proxy could not be verified.
var ErrCertificate = errors.New("could not verify the TLS certificate for the catalogue connection")

// ErrUnavailable means no reply arrived and the caller can use the embedded baseline.
var ErrUnavailable = errors.New("could not get a reply from the catalogue server or proxy")

var errInsecureProxy = errors.New("proxy credentials require an HTTPS proxy")

func (c client) fetch(ctx context.Context, key *ecdsa.PublicKey) (Revision, error) {
	download, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	request, err := http.NewRequestWithContext(download, http.MethodGet, c.server.URL, nil)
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
	// Bound the wait for a proxy tunnel as well as pauses between reads.
	// Progress can extend this timer but never the HTTP client's deadline.
	idle := time.AfterFunc(idleTimeout, func() { cancel(context.DeadlineExceeded) })
	defer idle.Stop()
	response, err := httpClient.Do(request)
	if err != nil {
		if errors.Is(err, context.Canceled) && context.Cause(download) == context.DeadlineExceeded {
			return Revision{}, ErrUnavailable
		}
		return Revision{}, connectionError(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return Revision{}, fmt.Errorf("catalogue server returned HTTP %d", response.StatusCode)
	}
	idle.Reset(idleTimeout)
	body, err := io.ReadAll(io.LimitReader(progressReader{response.Body, idle}, maxDownload+1))
	if err != nil {
		return Revision{}, errors.New("could not read the complete catalogue response")
	}
	return verifyAndParse(body, key)
}

type progressReader struct {
	body io.Reader
	idle *time.Timer
}

func (r progressReader) Read(p []byte) (int, error) {
	n, err := r.body.Read(p)
	if n > 0 {
		r.idle.Reset(idleTimeout)
	}
	return n, err
}

// connectionError reports a failure before headers arrive without exposing
// the server URL or proxy credentials.
func connectionError(err error) error {
	if errors.Is(err, errInsecureProxy) {
		return errInsecureProxy
	}
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return ErrCertificate
	}
	if proxyError, ok := errors.AsType[proxyStatusError](err); ok {
		return proxyError
	}
	if dial, ok := errors.AsType[*dialError](err); ok {
		return dial
	}
	network, ok := errors.AsType[net.Error](err)
	if (ok && network.Timeout()) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || isConnectionReset(err) {
		return ErrUnavailable
	}
	return ErrConnection
}

// dialError keeps the cause for errors.Is and errors.As without printing
// the dialled address or any details from the enclosing HTTP request.
type dialError struct{ cause error }

func (e *dialError) Error() string {
	if _, ok := errors.AsType[*net.DNSError](e.cause); ok {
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
		Proxy: catalogueProxy,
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

// catalogueProxy checks only the proxy selected for this request.
func catalogueProxy(request *http.Request) (*url.URL, error) {
	proxy, err := http.ProxyFromEnvironment(request)
	if err != nil || proxy == nil {
		return nil, err
	}
	if err := checkProxyCredentials(proxy); err != nil {
		return nil, err
	}
	return proxy, nil
}

// checkProxyCredentials runs before dialing. CONNECT can send credentials
// before the TLS handshake with the catalogue server.
func checkProxyCredentials(proxy *url.URL) error {
	if proxy.User != nil && proxy.Scheme != "https" {
		return errInsecureProxy
	}
	return nil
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
