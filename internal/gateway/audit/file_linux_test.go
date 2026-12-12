package audit

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestOpenRecoversInterruptedRotation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	archive := ArchivePath(path)
	const record = "{}\n"
	if err := os.WriteFile(path, []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
	// The old file has both names, but the new file was never installed.
	if err := os.Link(path, archive); err != nil {
		t.Fatal(err)
	}
	file, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := os.Lstat(archive); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("archive still aliases active file: %v", err)
	}
	if _, err := file.WriteString(record); err != nil {
		t.Fatal(err)
	}
	next, _, err := Rotate(file, path, nil, 1024)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	if saved, err := os.ReadFile(archive); err != nil || string(saved) != record+record {
		t.Fatalf("archive after retry = %q, %v", saved, err)
	}
	if Matches(next, archive) {
		t.Fatal("archive still receives active writes")
	}
}

func TestOpenPreservesDistinctArchiveAndSymlink(t *testing.T) {
	for _, kind := range []string{"regular", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "events.jsonl")
			archive := ArchivePath(path)
			var err error
			if kind == "regular" {
				err = os.WriteFile(archive, []byte("original"), 0o600)
			} else {
				err = os.Symlink(path, archive)
			}
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.Lstat(archive)
			if err != nil {
				t.Fatal(err)
			}
			file, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			if after, err := os.Lstat(archive); err != nil || !os.SameFile(before, after) {
				t.Error("startup changed an independent directory entry")
			}
		})
	}
}
