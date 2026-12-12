// Package catalogue reads verified revisions of the catalogue of component definitions.
// Each entry retains its parsed definition, original YAML and the files it names.
// Entry.Digest covers all those source bytes. Entry.YAMLDigest covers the YAML alone.
package catalogue

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/grauzone-labs/prompt-jail/internal/definition"
)

// Source records how the client obtained a verified catalogue.
type Source string

const (
	Embedded Source = "embedded"
	Remote   Source = "remote"
)

// Revision holds one verified catalogue revision.
type Revision struct {
	Version uint64
	Source  Source
	entries []Entry
	digest  [sha256.Size]byte
}

// List returns the summaries for kind sorted by component name.
func (r Revision) List(kind definition.Kind) []Summary {
	var summaries []Summary
	for _, entry := range r.entries {
		if d := entry.parsed; d.Kind == kind {
			summaries = append(summaries, Summary{Kind: d.Kind, Name: d.Name, Version: d.Version, Description: d.Description})
		}
	}
	return summaries
}

// Lookup returns a verified definition and its files from this revision.
func (r Revision) Lookup(kind definition.Kind, name string) (Entry, bool) {
	for _, entry := range r.entries {
		if entry.parsed.Kind == kind && entry.parsed.Name == name {
			return entry, true
		}
	}
	return Entry{}, false
}

type definitionDocument struct {
	YAML  string            `json:"yaml"`
	Files map[string][]byte `json:"files"`
}

//go:embed baseline.json
var baseline []byte

// The initial empty catalogue ships with a one-use key. Only source builds
// without a server use this public key. The private key was discarded.
const sourcePublicKey = "MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAELWxZNdoqUaAoxcfwrd3Bm8ZaZcMXw8Hi5yyNkuYcoB+LRgOELEaXX6LpqWaj7VZ3K7w41H7NpMyh2893uLJAXg=="

// ErrRemote identifies a failed attempt to use the remote catalogue after
// the embedded baseline passed verification.
var ErrRemote = errors.New("remote catalogue was not used")

// Load verifies the embedded baseline and, in a configured build, tries to
// fetch the catalogue over HTTPS. Both use the same pinned public key.
// Offline mode skips the request and still verifies the baseline.
func Load(ctx context.Context, offline bool) (Revision, error) {
	c := client{address: releaseURL, publicKey: releasePublicKey, baseline: baseline, offline: offline}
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
	key, err := publisherKey(c.publicKey)
	if err != nil {
		return Revision{}, err
	}
	embedded, err := verifyAndParse(c.baseline, key, Embedded)
	if err != nil {
		return Revision{}, fmt.Errorf("invalid embedded baseline: %w", err)
	}
	if c.offline || c.address == "" {
		return embedded, nil
	}
	remote, err := c.fetch(ctx, key)
	if errors.Is(err, errUnavailable) {
		return embedded, nil
	}
	if err == nil {
		err = remote.checkVersion(embedded)
	}
	if err != nil {
		return Revision{}, fmt.Errorf("%w: %w", ErrRemote, err)
	}
	return remote, nil
}

func (remote Revision) checkVersion(embedded Revision) error {
	if remote.Version < embedded.Version {
		return fmt.Errorf("remote catalogue version %d is older than embedded version %d", remote.Version, embedded.Version)
	}
	if remote.Version == embedded.Version && remote.digest != embedded.digest {
		return fmt.Errorf("remote catalogue differs from the embedded baseline at version %d", embedded.Version)
	}
	return nil
}

// InvalidDefinition identifies a definition that failed validation in a
// signed catalogue. Keep individual problems available for CLI diagnostics.
type InvalidDefinition struct {
	Position int // One-based position in the definitions array.
	Problems []definition.Problem
}

func (e *InvalidDefinition) Error() string {
	return fmt.Sprintf("catalogue definition %d is invalid", e.Position)
}

// Report the location without copying unbounded keys or values into errors.
func documentError(err error) error {
	var syntax *jsontext.SyntacticError
	if errors.As(err, &syntax) {
		if errors.Is(err, jsontext.ErrDuplicateName) {
			return fmt.Errorf("catalogue document has a duplicate field at byte offset %d", syntax.ByteOffset)
		}
		return fmt.Errorf("catalogue document has invalid JSON at byte offset %d", syntax.ByteOffset)
	}
	var value *json.SemanticError
	if errors.As(err, &value) {
		if errors.Is(err, json.ErrUnknownName) {
			return fmt.Errorf("catalogue document has an unknown field at byte offset %d", value.ByteOffset)
		}
		return fmt.Errorf("catalogue document has an invalid value at byte offset %d", value.ByteOffset)
	}
	return errors.New("catalogue document is not valid JSON")
}

func parse(data []byte, source Source) (Revision, error) {
	var document struct {
		Schema      uint64               `json:"schema"`
		Version     uint64               `json:"version"`
		Definitions []definitionDocument `json:"definitions"`
	}
	if err := json.Unmarshal(data, &document, json.RejectUnknownMembers(true)); err != nil {
		return Revision{}, documentError(err)
	}
	if document.Schema != 1 || document.Version == 0 || document.Definitions == nil {
		return Revision{}, errors.New("catalogue must use schema 1 and contain a positive version and a definitions array")
	}

	revision := Revision{Version: document.Version, Source: source}
	type component struct {
		kind definition.Kind
		name string
	}
	seen := make(map[component]struct{}, len(document.Definitions))
	for i, doc := range document.Definitions {
		def, err := definition.Parse([]byte(doc.YAML))
		var invalid *definition.InvalidError
		if errors.As(err, &invalid) {
			return Revision{}, &InvalidDefinition{Position: i + 1, Problems: invalid.Problems}
		}
		if err != nil {
			return Revision{}, err
		}
		if err := checkFiles(def.RequiredFiles(), doc.Files); err != nil {
			return Revision{}, fmt.Errorf("catalogue definition %d: %w", i+1, err)
		}
		id := component{def.Kind, def.Name}
		if _, ok := seen[id]; ok {
			return Revision{}, fmt.Errorf("catalogue defines %s %q more than once", def.Kind, def.Name)
		}
		seen[id] = struct{}{}
		revision.entries = append(revision.entries, Entry{
			parsed:  def,
			content: doc,
		})
	}
	slices.SortFunc(revision.entries, func(a, b Entry) int {
		if byKind := strings.Compare(string(a.parsed.Kind), string(b.parsed.Kind)); byKind != 0 {
			return byKind
		}
		return strings.Compare(a.parsed.Name, b.parsed.Name)
	})
	return revision, nil
}

// checkFiles requires exactly the paths returned by Definition.RequiredFiles,
// including any file with zero bytes.
func checkFiles(paths []string, files map[string][]byte) error {
	for _, path := range paths {
		if files[path] == nil {
			return fmt.Errorf("the file %q is missing", path)
		}
	}
	if len(files) == len(paths) {
		return nil
	}
	for _, path := range slices.Sorted(maps.Keys(files)) {
		if _, referenced := slices.BinarySearch(paths, path); referenced {
			continue
		}
		// Extra keys have never passed the definition path checks.
		// Avoid printing unbounded text or possible URL credentials.
		if len(path) > 80 || strings.ContainsAny(path, ":?#@") {
			return errors.New("the catalogue contains a file that no step references")
		}
		return fmt.Errorf("no step references the file %q", path)
	}
	return nil
}
