package catalogue

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"maps"
	"slices"

	"github.com/grauzone-labs/prompt-jail/internal/definition"
)

// Summary is the part of a verified definition shown by the list commands.
type Summary struct {
	Kind        definition.Kind
	Name        string
	Version     string
	Description string
}

// Entry owns the original YAML and every file it names. Each consumer gets a
// copy of any mutable data, so it cannot change the contents after verification.
type Entry struct {
	parsed  *definition.Definition
	content definitionDocument
}

// Definition returns a caller-owned copy of the definition parsed during
// verification. Changes to it cannot affect another consumer of this entry.
func (e Entry) Definition() *definition.Definition { return e.parsed.Clone() }

// YAML returns the exact text that passed definition.Parse.
func (e Entry) YAML() string { return e.content.YAML }

// YAMLDigest identifies the YAML alone. Use Digest for the whole entry.
func (e Entry) YAMLDigest() [sha256.Size]byte {
	return sha256.Sum256([]byte(e.content.YAML))
}

// Digest binds the exact definition and all its files to one SHA-256 digest.
// Hash the YAML followed by each (path, file) pair sorted by path. Prefix
// every string or byte sequence with its eight-byte big-endian byte length
// so that moving a boundary between fields cannot give the same input.
func (e Entry) Digest() [sha256.Size]byte {
	h := sha256.New()
	write := func(data []byte) {
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(data)))
		h.Write(size[:])
		h.Write(data)
	}
	write([]byte(e.content.YAML))
	for _, path := range slices.Sorted(maps.Keys(e.content.Files)) {
		write([]byte(path))
		write(e.content.Files[path])
	}
	return [sha256.Size]byte(h.Sum(nil))
}

// File returns a caller-owned copy of a verified file. The name is the
// relative path as written in the definition.
func (e Entry) File(name string) ([]byte, bool) {
	data, present := e.content.Files[name]
	return bytes.Clone(data), present
}
