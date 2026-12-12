package catalogue

import (
	"context"
	_ "embed"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
)

//go:embed baseline.json
var baseline []byte

// serverSettings holds null in source builds. A configured build supplies
// the URL, trust root and signed baseline in one Go overlay.
// Server settings are never read from a downloaded document.
//
//go:embed server.json
var serverSettings []byte

type server struct {
	URL       string `json:"url"`
	PublicKey string `json:"public_key"`
}

// Source builds use this key only to verify the repository's embedded
// baseline. They have no catalogue server and never download revisions.
const sourcePublicKey = "MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEmMjSFW2yF2RwKqYdXYhJvG6Kze8vcxdDYdj8zj/2HpqGEi5fvwuc4FWdu0zyePwJdyxp8Iuvmw1g3EfppsQ2bQ=="

// ErrDownload identifies a failed attempt to use a catalogue download after
// the embedded baseline passed verification.
var ErrDownload = errors.New("catalogue download failed")

// Options selects how to obtain the catalogue.
type Options struct {
	// Offline prevents all network requests.
	Offline bool
	// AllowFallback permits an automatic switch to the baseline on an
	// outage. Without it, a failed download always returns an error.
	AllowFallback bool
}

// Load verifies the embedded baseline and, in a configured build, tries to
// fetch the catalogue over HTTPS. Both use the same pinned public key.
// Offline mode skips the request and still verifies the baseline.
//
// With AllowFallback, an outage returns the verified baseline with no error
// and Source() == Fallback. Callers must check Source() before relying
// on a download, particularly when selecting a definition to install.
// Remote does not establish freshness. A server can replay an older
// signed revision that still passes the embedded baseline checks.
func Load(ctx context.Context, options Options) (Revision, error) {
	return loadWithSettings(ctx, options, serverSettings)
}

func loadWithSettings(ctx context.Context, options Options, raw []byte) (Revision, error) {
	var settings *server
	if err := json.Unmarshal(raw, &settings, json.RejectUnknownMembers(true)); err != nil {
		return Revision{}, errors.New("invalid embedded catalogue server settings")
	}
	c := client{server: settings, baseline: baseline, options: options}
	return c.load(ctx)
}

type client struct {
	server    *server
	baseline  []byte
	options   Options
	transport http.RoundTripper
}

func (c client) load(ctx context.Context) (Revision, error) {
	publicKey := sourcePublicKey
	if c.server != nil {
		if err := checkServerURL(c.server.URL); err != nil {
			return Revision{}, err
		}
		publicKey = c.server.PublicKey
	}
	key, err := parsePublicKey(publicKey)
	if err != nil {
		return Revision{}, err
	}
	embedded, err := verifyAndParse(c.baseline, key)
	if err != nil {
		return Revision{}, fmt.Errorf("invalid embedded baseline: %w", err)
	}
	if c.server == nil {
		embedded.source = Unconfigured
		return embedded, nil
	}
	if c.options.Offline {
		embedded.source = Offline
		return embedded, nil
	}
	remote, err := c.fetch(ctx, key)
	if ctx.Err() != nil {
		return Revision{}, ctx.Err()
	}
	if c.options.AllowFallback && errors.Is(err, ErrUnavailable) {
		embedded.source = Fallback
		embedded.fallbackCause = err
		return embedded, nil
	}
	if err == nil {
		err = checkRevisionOrder(remote, embedded)
	}
	if err != nil {
		return Revision{}, fmt.Errorf("%w: %w", ErrDownload, err)
	}
	remote.source = Remote
	return remote, nil
}

func checkRevisionOrder(remote, embedded Revision) error {
	if remote.version < embedded.version {
		return fmt.Errorf("downloaded catalogue version %d is older than embedded version %d", remote.version, embedded.version)
	}
	if remote.version == embedded.version && remote.documentDigest != embedded.documentDigest {
		return fmt.Errorf("downloaded catalogue differs from the embedded baseline at version %d", embedded.version)
	}
	return nil
}
