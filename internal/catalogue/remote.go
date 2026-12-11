package catalogue

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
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

func fetch(ctx context.Context, address string, key *ecdsa.PublicKey) (Snapshot, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return Snapshot{}, errors.New("catalogue endpoint is invalid")
	}
	request.Header.Set("Accept", "application/json")
	client := http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	response, err := client.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return Snapshot{}, ctx.Err()
		}
		if unreachable(err) {
			return Snapshot{}, errUnavailable
		}
		// Network errors can include the endpoint and proxy credentials.
		return Snapshot{}, errors.New("could not connect securely to the catalogue server")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return Snapshot{}, fmt.Errorf("catalogue server returned HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxDownload+1))
	if err != nil {
		return Snapshot{}, errors.New("could not read the complete catalogue response")
	}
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
	return parse(signed.Catalogue, "remote")
}

// unreachable is used only before receiving a response. An invalid TLS
// certificate, a refused redirect or a failed response is a catalogue error.
func unreachable(err error) bool {
	var dns *net.DNSError
	var op *net.OpError
	var network net.Error
	return errors.As(err, &dns) ||
		(errors.As(err, &op) && op.Op == "dial") ||
		(errors.As(err, &network) && network.Timeout())
}

func publisherKey(address, encodedKey string) (*ecdsa.PublicKey, error) {
	endpoint, err := url.Parse(address)
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.Fragment != "" {
		return nil, errors.New("catalogue endpoint must be an HTTPS URL without user information or a fragment")
	}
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
