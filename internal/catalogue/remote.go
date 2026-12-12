package catalogue

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json/jsontext"
	json "encoding/json/v2"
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
	bundleType  = "application/vnd.dev.sigstore.bundle.v0.3+json"
)

var errUnavailable = errors.New("catalogue server is unreachable")

type signedCatalogue struct {
	Catalogue []byte `json:"catalogue"`
	Bundle    struct {
		MediaType            string `json:"mediaType"`
		VerificationMaterial struct {
			PublicKey            *struct{}      `json:"publicKey"`
			Certificate          jsontext.Value `json:"certificate"`
			X509CertificateChain jsontext.Value `json:"x509CertificateChain"`
		} `json:"verificationMaterial"`
		DSSEEnvelope     jsontext.Value `json:"dsseEnvelope"`
		MessageSignature struct {
			MessageDigest struct {
				Algorithm string `json:"algorithm"`
				Digest    []byte `json:"digest"`
			} `json:"messageDigest"`
			Signature []byte `json:"signature"`
		} `json:"messageSignature"`
	} `json:"bundle"`
}

func (c client) fetch(ctx context.Context, key *ecdsa.PublicKey) (Snapshot, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.address, nil)
	if err != nil {
		return Snapshot{}, errors.New("catalogue endpoint is invalid")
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
			return Snapshot{}, ctx.Err()
		}
		if unreachable(err) {
			return Snapshot{}, errUnavailable
		}
		// Network errors can include the endpoint and proxy credentials.
		var certificate *tls.CertificateVerificationError
		if errors.As(err, &certificate) {
			return Snapshot{}, errors.New("could not verify the TLS certificate for the catalogue connection")
		}
		return Snapshot{}, errors.New("could not connect to the catalogue server. Check your network and proxy settings")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return Snapshot{}, fmt.Errorf("catalogue server returned HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxDownload+1))
	if err != nil {
		return Snapshot{}, errors.New("could not read the complete catalogue response")
	}
	return verifyAndParse(body, key, Remote)
}

func verifyAndParse(body []byte, key *ecdsa.PublicKey, source Source) (Snapshot, error) {
	if len(body) > maxDownload {
		return Snapshot{}, errors.New("catalogue response exceeds the 16 MiB limit")
	}

	var signed signedCatalogue
	if err := json.Unmarshal(body, &signed); err != nil || len(signed.Catalogue) == 0 {
		return Snapshot{}, errors.New("catalogue response does not contain a valid signed catalogue")
	}
	if err := signed.verify(key); err != nil {
		return Snapshot{}, err
	}
	return parse(signed.Catalogue, source)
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

func publisherKey(encodedKey string) (*ecdsa.PublicKey, error) {
	der, err := base64.StdEncoding.DecodeString(encodedKey)
	if err != nil {
		return nil, errors.New("catalogue publisher key is not base64-encoded")
	}
	key, err := x509.ParsePKIXPublicKey(der)
	publicKey, ok := key.(*ecdsa.PublicKey)
	if err != nil || !ok || publicKey.Curve != elliptic.P256() {
		return nil, errors.New("catalogue publisher key must be a DER-encoded ECDSA P-256 public key")
	}
	return publicKey, nil
}

// verify checks a keyed Cosign blob signature over the exact catalogue bytes.
// The only authority is the pinned publisher key. The bundle's key hint,
// timestamps and transparency log entries do not participate in verification.
func (s signedCatalogue) verify(key *ecdsa.PublicKey) error {
	material := s.Bundle.VerificationMaterial
	if s.Bundle.MediaType != bundleType || material.PublicKey == nil ||
		len(material.Certificate) != 0 || len(material.X509CertificateChain) != 0 || len(s.Bundle.DSSEEnvelope) != 0 {
		return errors.New("catalogue signature must be a keyed Cosign v0.3 blob bundle")
	}
	signature := s.Bundle.MessageSignature
	digest := sha256.Sum256(s.Catalogue)
	if signature.MessageDigest.Algorithm != "SHA2_256" ||
		!bytes.Equal(signature.MessageDigest.Digest, digest[:]) ||
		!ecdsa.VerifyASN1(key, digest[:], signature.Signature) {
		return errors.New("catalogue signature does not match the catalogue and publisher key")
	}
	return nil
}
