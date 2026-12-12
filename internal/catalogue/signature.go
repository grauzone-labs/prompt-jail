package catalogue

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
)

const (
	bundleType     = "application/vnd.dev.sigstore.bundle.v0.3+json"
	maxDownloadMiB = 16 // signed catalogue and bundle, embedded or downloaded
	maxDownload    = maxDownloadMiB << 20
)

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

func verifyAndParse(body []byte, key *ecdsa.PublicKey) (Revision, error) {
	if len(body) > maxDownload {
		return Revision{}, fmt.Errorf("signed catalogue exceeds the %d MiB limit", maxDownloadMiB)
	}

	var signed signedCatalogue
	if err := json.Unmarshal(body, &signed); err != nil || len(signed.Catalogue) == 0 {
		return Revision{}, errors.New("signed catalogue is missing or malformed")
	}
	digest, err := signed.verify(key)
	if err != nil {
		return Revision{}, err
	}
	revision, err := parse(signed.Catalogue)
	if err != nil {
		return Revision{}, err
	}
	revision.documentDigest = digest
	return revision, nil
}

func parsePublicKey(encodedKey string) (*ecdsa.PublicKey, error) {
	der, err := base64.StdEncoding.DecodeString(encodedKey)
	if err != nil {
		return nil, errors.New("catalogue public key is not base64-encoded")
	}
	key, err := x509.ParsePKIXPublicKey(der)
	publicKey, ok := key.(*ecdsa.PublicKey)
	if err != nil || !ok || publicKey.Curve != elliptic.P256() {
		return nil, errors.New("catalogue public key must be a DER-encoded ECDSA P-256 public key")
	}
	return publicKey, nil
}

// verify checks a keyed Cosign blob signature over the exact catalogue bytes.
// The only authority is the pinned public key. The bundle's key hint,
// timestamps and transparency log entries do not participate in verification.
func (s signedCatalogue) verify(key *ecdsa.PublicKey) ([sha256.Size]byte, error) {
	material := s.Bundle.VerificationMaterial
	if s.Bundle.MediaType != bundleType || material.PublicKey == nil ||
		len(material.Certificate) != 0 || len(material.X509CertificateChain) != 0 || len(s.Bundle.DSSEEnvelope) != 0 {
		return [sha256.Size]byte{}, errors.New("catalogue signature is missing or uses an unsupported format")
	}
	digest := sha256.Sum256(s.Catalogue)
	signature := s.Bundle.MessageSignature
	if signature.MessageDigest.Algorithm != "SHA2_256" ||
		!bytes.Equal(signature.MessageDigest.Digest, digest[:]) ||
		!ecdsa.VerifyASN1(key, digest[:], signature.Signature) {
		return [sha256.Size]byte{}, errors.New("catalogue signature rejected because it does not match the catalogue and public key")
	}
	return digest, nil
}
