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

// Release builds stamp these with the publisher's HTTPS endpoint and the
// base64-encoded DER public key. An unstamped build has only the baseline.
var (
	releaseURL       string
	releasePublicKey string
)

const (
	maxDownload = 16 << 20 // 16 MiB for the signed catalogue and its bundle
	timeout     = 5 * time.Second
)

var errUnavailable = errors.New("catalogue server is unreachable")

func (c client) fetch(ctx context.Context, key *ecdsa.PublicKey) (Revision, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.address, nil)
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
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	defer httpClient.CloseIdleConnections()
	response, err := httpClient.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return Revision{}, ctx.Err()
		}
		if errors.Is(err, errUnavailable) || unreachable(err) {
			return Revision{}, errUnavailable
		}
		// Network errors can include the endpoint and proxy credentials.
		var certificate *tls.CertificateVerificationError
		if errors.As(err, &certificate) {
			return Revision{}, errors.New("could not verify the TLS certificate for the catalogue connection")
		}
		return Revision{}, errors.New("could not connect to the catalogue server. Check your network and proxy settings")
	}
	defer response.Body.Close()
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

// Only a proxy establishing the HTTPS tunnel can report an upstream outage
// here. An HTTP error from the catalogue server itself always fails the call.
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
