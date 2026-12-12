package catalogue

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net/http"
)

//go:embed baseline.json
var baseline []byte

// The initial empty catalogue ships with a one-use key. Only source builds
// without a server use this public key. The private key was discarded.
const sourcePublicKey = "MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAELWxZNdoqUaAoxcfwrd3Bm8ZaZcMXw8Hi5yyNkuYcoB+LRgOELEaXX6LpqWaj7VZ3K7w41H7NpMyh2893uLJAXg=="

// ErrRemote identifies a failed attempt to use a catalogue download after
// the embedded baseline passed verification.
var ErrRemote = errors.New("catalogue download failed")

// Options selects how to obtain the catalogue.
type Options struct {
	// Offline prevents all network requests.
	Offline bool
}

// Load verifies the embedded baseline and, in a configured build, tries to
// fetch the catalogue over HTTPS. Both use the same pinned public key.
// Offline mode skips the request and still verifies the baseline.
func Load(ctx context.Context, options Options) (Revision, error) {
	c := client{address: releaseURL, publicKey: releasePublicKey, baseline: baseline, offline: options.Offline}
	return c.load(ctx)
}

type client struct {
	address   string
	publicKey string
	baseline  []byte
	offline   bool
	transport http.RoundTripper
}

func (c client) load(ctx context.Context) (Revision, error) {
	if c.address == "" && c.publicKey == "" {
		c.publicKey = sourcePublicKey
	} else if err := checkEndpoint(c.address); err != nil {
		return Revision{}, err
	}
	key, err := parsePublicKey(c.publicKey)
	if err != nil {
		return Revision{}, err
	}
	embedded, err := verifyAndParse(c.baseline, key, Embedded)
	if err != nil {
		return Revision{}, fmt.Errorf("invalid embedded baseline: %w", err)
	}
	embedded.NoServer = c.address == ""
	if c.offline || embedded.NoServer {
		return embedded, nil
	}
	remote, err := c.fetch(ctx, key)
	if ctx.Err() != nil {
		return Revision{}, ctx.Err()
	}
	if errors.Is(err, errUnavailable) {
		embedded.Fallback = true
		return embedded, nil
	}
	if err == nil {
		err = checkVersion(remote, embedded)
	}
	if err != nil {
		return Revision{}, fmt.Errorf("%w: %w", ErrRemote, err)
	}
	return remote, nil
}

func checkVersion(remote, embedded Revision) error {
	if remote.Version < embedded.Version {
		return fmt.Errorf("downloaded catalogue version %d is older than embedded version %d", remote.Version, embedded.Version)
	}
	if remote.Version == embedded.Version && remote.digest != embedded.digest {
		return fmt.Errorf("downloaded catalogue differs from the embedded baseline at version %d", embedded.Version)
	}
	return nil
}
