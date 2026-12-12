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
	httpClient := http.Client{
		Transport: c.transport,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	response, err := httpClient.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return Revision{}, ctx.Err()
		}
		if unreachable(err) {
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

// unreachable is used only before receiving a response. An invalid TLS
// certificate, a refused redirect or a failed response is a catalogue error.
func unreachable(err error) bool {
	var network net.Error
	if errors.As(err, &network) && network.Timeout() {
		return true
	}
	// A refused proxy connection wraps the dial error in another OpError
	// ("proxyconnect"). Only a failed dial means the proxy is unreachable.
	// An HTTP refusal from a reachable proxy must still fail the command.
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
