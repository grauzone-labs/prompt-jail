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
	c := client{serverURL: releaseServerURL, publicKey: releasePublicKey, baseline: baseline, offline: options.Offline}
	return c.load(ctx)
}

type client struct {
	serverURL string
	publicKey string
	baseline  []byte
	offline   bool
	transport http.RoundTripper
}

func (c client) load(ctx context.Context) (Revision, error) {
	if c.serverURL == "" && c.publicKey == "" {
		c.publicKey = sourcePublicKey
	} else if err := checkServerURL(c.serverURL); err != nil {
		return Revision{}, err
	}
	key, err := parsePublicKey(c.publicKey)
	if err != nil {
		return Revision{}, err
	}
	embedded, err := verifyAndParse(c.baseline, key)
	if err != nil {
		return Revision{}, fmt.Errorf("invalid embedded baseline: %w", err)
	}
	if c.serverURL == "" {
		embedded.source = Unconfigured
		return embedded, nil
	}
	if c.offline {
		embedded.source = Offline
		return embedded, nil
	}
	remote, err := c.fetch(ctx, key)
	if ctx.Err() != nil {
		return Revision{}, ctx.Err()
	}
	if errors.Is(err, errUnavailable) {
		embedded.source = Fallback
		return embedded, nil
	}
	if err == nil {
		err = checkVersion(remote, embedded)
	}
	if err != nil {
		return Revision{}, fmt.Errorf("%w: %w", ErrRemote, err)
	}
	remote.source = Remote
	return remote, nil
}

func checkVersion(remote, embedded Revision) error {
	if remote.version < embedded.version {
		return fmt.Errorf("downloaded catalogue version %d is older than embedded version %d", remote.version, embedded.version)
	}
	if remote.version == embedded.version && remote.digest != embedded.digest {
		return fmt.Errorf("downloaded catalogue differs from the embedded baseline at version %d", embedded.version)
	}
	return nil
}
