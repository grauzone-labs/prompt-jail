// Package catalogue reads verified revisions of the catalogue of component definitions.
// Each entry retains its parsed definition, original YAML and the files it names.
// Entry.Digest covers all those source bytes.
package catalogue

import (
	"crypto/sha256"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/grauzone-labs/prompt-jail/internal/definition"
)

// Source records how the client obtained a verified catalogue.
type Source string

const (
	Remote       Source = "remote"       // A verified download.
	Offline      Source = "offline"      // The caller disabled downloads.
	Unconfigured Source = "unconfigured" // The build has no catalogue server.
	Fallback     Source = "fallback"     // The catalogue server or proxy was unavailable.
)

// Revision holds one verified catalogue revision.
type Revision struct {
	version        uint64
	source         Source
	fallbackCause  error
	entries        []Entry
	documentDigest [sha256.Size]byte
}

// Source reports how Load obtained this revision.
func (r Revision) Source() Source { return r.source }

// FallbackCause returns the download failure that led to automatic
// fallback, or nil when the caller received the requested revision.
// Error returns a safe message. Unwrapping a dial failure can reveal
// the server or proxy address, so keep the cause out of user output.
func (r Revision) FallbackCause() error { return r.fallbackCause }

// Version returns the version in the signed document.
func (r Revision) Version() uint64 { return r.version }

// DocumentDigest returns the SHA-256 of the exact signed catalogue document,
// excluding the signature bundle.
func (r Revision) DocumentDigest() [sha256.Size]byte { return r.documentDigest }

// List returns the summaries for kind sorted by component name.
func (r Revision) List(kind definition.Kind) []Summary {
	var summaries []Summary
	for _, entry := range r.entries {
		if d := entry.parsed; d.Kind == kind {
			summaries = append(summaries, Summary{Name: d.Name, Version: d.Version, Description: d.Description})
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

// InvalidDefinitionError identifies a definition that failed validation in a
// signed catalogue. Keep individual problems available for CLI diagnostics.
type InvalidDefinitionError struct {
	Position int // One-based position in the definitions array.
	Problems []definition.Problem
}

func (e *InvalidDefinitionError) Error() string {
	return fmt.Sprintf("catalogue definition %d is invalid", e.Position)
}

// documentError reports the location without echoing unbounded keys or values.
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

const (
	cataloguePurpose = "prompt-jail/catalogue"
	supportedSchema  = 1
)

type documentHeader struct {
	Purpose string `json:"purpose"`
	Schema  uint64 `json:"schema"`
}

func unsupportedSchema(schema uint64) error {
	return fmt.Errorf("unsupported catalogue schema %d (this CLI supports schema %d)", schema, supportedSchema)
}

func parse(data []byte) (Revision, error) {
	var document struct {
		documentHeader
		Version     uint64               `json:"version"`
		Definitions []definitionDocument `json:"definitions"`
	}
	if err := json.Unmarshal(data, &document, json.RejectUnknownMembers(true)); err != nil {
		// A new schema may change fields before the decoder reaches schema.
		// Read just the header for diagnostics. Never accept a failed decode.
		var header documentHeader
		if json.Unmarshal(data, &header) == nil && header.Purpose == cataloguePurpose && header.Schema > supportedSchema {
			return Revision{}, unsupportedSchema(header.Schema)
		}
		return Revision{}, documentError(err)
	}
	if document.Purpose != cataloguePurpose {
		return Revision{}, errors.New("catalogue purpose must be " + cataloguePurpose)
	}
	if document.Schema == 0 {
		return Revision{}, fmt.Errorf("catalogue must use schema %d", supportedSchema)
	}
	if document.Schema != supportedSchema {
		return Revision{}, unsupportedSchema(document.Schema)
	}
	if document.Version == 0 || document.Definitions == nil {
		return Revision{}, errors.New("catalogue must contain a positive version and a definitions array")
	}

	revision := Revision{version: document.Version}
	type component struct {
		kind definition.Kind
		name string
	}
	seen := make(map[component]struct{}, len(document.Definitions))
	for i, doc := range document.Definitions {
		def, err := definition.Parse([]byte(doc.YAML))
		var invalid *definition.InvalidError
		if errors.As(err, &invalid) {
			return Revision{}, &InvalidDefinitionError{Position: i + 1, Problems: invalid.Problems}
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
// including any file with zero bytes. RequiredFiles returns sorted, unique
// paths, so the search for extra files can use binary search.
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
		const maxDisplayedPathBytes = 80
		const urlDelimiters = ":?#@"
		if len(path) > maxDisplayedPathBytes || strings.ContainsAny(path, urlDelimiters) {
			return errors.New("the catalogue contains a file that no step references")
		}
		return fmt.Errorf("no step references the file %q", path)
	}
	return nil
}
