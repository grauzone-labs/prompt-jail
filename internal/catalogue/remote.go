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

// Release builds stamp these with the catalogue server URL and the
// base64-encoded DER public key. An unstamped build has only the baseline.
var (
	releaseURL       string
	releasePublicKey string
)

const (
	maxDownload    = 16 << 20 // 16 MiB for the signed catalogue and its bundle
	headerTimeout  = 5 * time.Second
	requestTimeout = time.Minute
)

// ErrConnection is a connection failure that does not indicate an outage.
var ErrConnection = errors.New("the catalogue connection failed before the response headers arrived")

var errUnavailable = errors.New("catalogue server is unavailable")

func (c client) fetch(ctx context.Context, key *ecdsa.PublicKey) (Revision, error) {
	requestCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodGet, c.address, nil)
	if err != nil {
		return Revision{}, errors.New("catalogue endpoint is invalid")
	}
	request.Header.Set("Accept", "application/json")
	transport := c.transport
	if transport == nil {
		transport = newTransport()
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
	if !waitForHeaders.Stop() {
		// If headers arrived as the timer fired, we still own the body.
		if response != nil {
			response.Body.Close()
		}
		return Revision{}, errUnavailable
	}
	if err != nil {
		if errors.Is(err, errUnavailable) || unreachable(err) {
			return Revision{}, errUnavailable
		}
		// Network errors can include the endpoint and proxy credentials.
		var certificate *tls.CertificateVerificationError
		if errors.As(err, &certificate) {
			return Revision{}, errors.New("could not verify the TLS certificate for the catalogue connection")
		}
		return Revision{}, ErrConnection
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
	return verifyAndParse(body, key, Remote)
}

func newTransport() *http.Transport {
	return &http.Transport{
		Proxy:                  http.ProxyFromEnvironment,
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

// unreachable is used only before receiving a response. An invalid TLS
// certificate, a refused redirect or a failed response is a catalogue error.
func unreachable(err error) bool {
	var network net.Error
	if errors.As(err, &network) && network.Timeout() {
		return true
	}
	// A refused proxy connection wraps the dial error in another OpError
	// ("proxyconnect"). Look through the wrapper for the dial error.
	for err != nil {
		switch cause := err.(type) {
		case *net.DNSError:
			return true
		case *net.OpError:
			if cause.Op == "dial" {
				return true
			}
		}
		err = errors.Unwrap(err)
	}
	return false
}

func checkEndpoint(address string) error {
	endpoint, err := url.Parse(address)
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.Fragment != "" {
		return errors.New("catalogue endpoint must be an HTTPS URL without user information or a fragment")
	}
	return nil
}
