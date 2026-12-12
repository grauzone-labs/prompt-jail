package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
)

// VolumeReferences reads only the saved label values of deleted sandboxes.
// It neither contacts an adapter nor asserts that any volumes still exist.
func (l Lifecycle) VolumeReferences(ctx context.Context) ([]Record, []RecordError, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	root, err := openStateRoot(l.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	scan, err := scanRecords(ctx, root, referencePrefix)
	return scan.records, scan.problems, err
}

// VolumeReferenceFile names the inactive record saved by a default delete.
// The components are validated, contain no dots and include the identifier,
// so a later sandbox with the same name gets a separate reference.
func (r Record) VolumeReferenceFile() string {
	return fmt.Sprintf("%s%s.%s.%s%s", referencePrefix, r.Name, r.Backend, r.ID, recordSuffix)
}

// ReferenceHints distinguishes saved label values from files that need attention.
type ReferenceHints struct {
	Readable   bool
	Unreadable bool
}

// VolumeReferenceHints reports saved label values for a sandbox name.
// Matching files that fail validation cannot supply trusted labels. Neither
// kind reserves the name. A failed lookup never changes the create result.
func (l Lifecycle) VolumeReferenceHints(ctx context.Context, name backend.SandboxName) ReferenceHints {
	var hints ReferenceHints
	if name.Validate() != nil {
		return hints
	}
	root, err := openStateRoot(l.Dir)
	if err != nil {
		return hints
	}
	defer root.Close()
	// A glob can match extra dots. Only attribute a file to this name if
	// the backend and identifier are valid filename components too.
	prefix := referencePrefix + string(name) + "."
	// Glob ignores directory read errors. Its only returned error is a
	// malformed pattern, which the validated name and fixed suffix preclude.
	files, _ := fs.Glob(root.FS(), prefix+"*.*"+recordSuffix)
	for _, file := range files {
		if ctx.Err() != nil || (hints.Readable && hints.Unreadable) {
			break
		}
		labels := strings.TrimSuffix(strings.TrimPrefix(file, prefix), recordSuffix)
		key, id, ok := strings.Cut(labels, ".")
		if !ok || backend.ValidateBackendName(key) != nil || backend.ID(id).Validate() != nil {
			continue
		}
		if _, problem := readStoredRecord(root, file, name); problem == nil {
			hints.Readable = true
		} else if !errors.Is(problem, fs.ErrNotExist) {
			hints.Unreadable = true
		}
	}
	return hints
}

func checkVolumeReferenceFree(root *os.Root, record Record) error {
	reference := record.VolumeReferenceFile()
	if _, err := root.Lstat(reference); err == nil {
		return referenceConflict(root, reference)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return storeReadError{referenceLookupError{err}}
	}
	return nil
}

// Preserve the filesystem error without disclosing its operation or path.
type referenceLookupError struct{ cause error }

func (e referenceLookupError) Unwrap() error { return e.cause }
func (e referenceLookupError) Error() string {
	return "could not check the volume reference. Check access to the state directory and retry"
}

type referenceConflictError struct{ path string }

func referenceConflict(root *os.Root, reference string) error {
	return &referenceConflictError{path: filepath.Join(root.Name(), reference)}
}

func (e *referenceConflictError) Unwrap() error { return fs.ErrExist }
func (e *referenceConflictError) Error() string {
	return fmt.Sprintf("cannot save volume reference %q: %v. Verify the existing volume reference and move it to a safe location outside the state directory first", e.path, fs.ErrExist)
}
