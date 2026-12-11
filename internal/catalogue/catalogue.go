// Package catalogue reads versioned snapshots of component definitions.
package catalogue

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/grauzone-labs/prompt-jail/internal/definition"
)

// Snapshot holds a catalogue revision and its validated definitions, sorted by
// kind and name. Each load owns its definitions.
type Snapshot struct {
	Version     uint64
	Source      string
	Definitions []Entry
}

// Entry pairs a parsed definition with its exact YAML text. A consumer that
// previews or installs a definition can retain the original text for both.
type Entry struct {
	Definition *definition.Definition
	yaml       string
	files      map[string][]byte
}

// YAML returns the exact bytes that produced the parsed definition.
func (e Entry) YAML() string { return e.yaml }

// Digest returns the SHA-256 digest of the original YAML bytes.
func (e Entry) Digest() [sha256.Size]byte { return sha256.Sum256([]byte(e.yaml)) }

// File returns a caller-owned copy of a verified companion file. The name
// is the relative path as written in the definition.
func (e Entry) File(name string) ([]byte, bool) {
	data, present := e.files[name]
	return bytes.Clone(data), present
}

type definitionDocument struct {
	YAML  string            `json:"yaml"`
	Files map[string][]byte `json:"files"`
}

//go:embed baseline.json
var baseline []byte

// Load verifies and reads the publisher's catalogue. When this build has no
// publisher, or the publisher cannot be reached, Load uses the baseline.
func Load(ctx context.Context) (Snapshot, error) {
	embedded, err := parse(baseline, "embedded")
	if err != nil {
		return Snapshot{}, fmt.Errorf("invalid embedded baseline: %w", err)
	}
	if releaseURL == "" && releasePublicKey == "" {
		return embedded, nil
	}
	key, err := publisherKey(releaseURL, releasePublicKey)
	if err != nil {
		return Snapshot{}, err
	}
	remote, err := fetch(ctx, releaseURL, key)
	if errors.Is(err, errUnavailable) {
		return embedded, nil
	}
	if err != nil {
		return Snapshot{}, err
	}
	if remote.Version < embedded.Version {
		return Snapshot{}, fmt.Errorf("remote catalogue version %d is older than embedded version %d", remote.Version, embedded.Version)
	}
	return remote, nil
}

func parse(data []byte, source string) (Snapshot, error) {
	var document struct {
		Schema      uint64               `json:"schema"`
		Version     uint64               `json:"version"`
		Definitions []definitionDocument `json:"definitions"`
	}
	if err := json.Unmarshal(data, &document, json.RejectUnknownMembers(true)); err != nil {
		return Snapshot{}, errors.New("catalogue document is not valid JSON for the catalogue schema")
	}
	if document.Schema != 1 || document.Version == 0 || document.Definitions == nil {
		return Snapshot{}, errors.New("catalogue must use schema 1 and contain a positive version and a definitions array")
	}

	snapshot := Snapshot{Version: document.Version, Source: source}
	type component struct {
		kind definition.Kind
		name string
	}
	seen := make(map[component]struct{}, len(document.Definitions))
	for i, source := range document.Definitions {
		def, err := definition.Parse([]byte(source.YAML))
		if err != nil {
			// Definition errors may quote source text. The publisher can run
			// definition preview on the original YAML to see those details.
			return Snapshot{}, fmt.Errorf("catalogue definition %d is invalid", i+1)
		}
		if err := checkCompanionFiles(def.Steps, source.Files); err != nil {
			return Snapshot{}, fmt.Errorf("catalogue definition %d %w", i+1, err)
		}
		id := component{def.Kind, def.Name}
		if _, ok := seen[id]; ok {
			return Snapshot{}, fmt.Errorf("catalogue defines %s %q more than once", def.Kind, def.Name)
		}
		seen[id] = struct{}{}
		snapshot.Definitions = append(snapshot.Definitions, Entry{Definition: def, yaml: source.YAML, files: source.Files})
	}
	slices.SortFunc(snapshot.Definitions, func(a, b Entry) int {
		if byKind := strings.Compare(string(a.Definition.Kind), string(b.Definition.Kind)); byKind != 0 {
			return byKind
		}
		return strings.Compare(a.Definition.Name, b.Definition.Name)
	})
	return snapshot, nil
}

// checkCompanionFiles matches files against the paths the definition parser
// validated. Every file a typed step can read from the definition folder must
// come from the catalogue document, including a file with zero bytes.
func checkCompanionFiles(steps []definition.Step, files map[string][]byte) error {
	paths := make(map[string]struct{})
	for _, step := range steps {
		switch s := step.(type) {
		case definition.NpmStep:
			paths[s.Lockfile] = struct{}{}
		case definition.PipStep:
			paths[s.Lockfile] = struct{}{}
		case definition.FilesStep:
			for _, file := range s.Files {
				paths[file.From] = struct{}{}
			}
		}
	}
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		if files[path] == nil {
			return fmt.Errorf("is missing %q in its companion files", path)
		}
	}
	if len(files) != len(paths) {
		return errors.New("contains a companion file that no step references")
	}
	return nil
}
