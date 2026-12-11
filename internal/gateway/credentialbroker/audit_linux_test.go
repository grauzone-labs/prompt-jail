package credentialbroker

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAuditFilePreservesRecordsAtItsLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(AuditFileLimit - 1); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	for _, wantWrite := range []bool{true, false} {
		audit, err := OpenAudit(path)
		if err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		writeErr := audit.appendLine([]byte("\n"), info.Size())
		if err := audit.Close(); err != nil {
			t.Fatal(err)
		}
		if (writeErr == nil) != wantWrite {
			t.Errorf("write with space available %v returned %v", wantWrite, writeErr)
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != AuditFileLimit {
		t.Errorf("final file size = %d, want %d", info.Size(), AuditFileLimit)
	}
}

func TestAuditFileRefusesLinksAndConcurrentWriters(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.jsonl")
	audit, err := OpenAudit(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { audit.Close() })

	if second, err := OpenAudit(path); err == nil {
		second.Close()
		t.Fatal("opened a concurrent writer")
	}
	if err := audit.Close(); err != nil {
		t.Fatal(err)
	}

	alias := filepath.Join(dir, "link")
	if err := os.Symlink(path, alias); err != nil {
		t.Fatal(err)
	}
	if second, err := OpenAudit(alias); err == nil {
		second.Close()
		t.Fatal("opened a writer through a symbolic link")
	}
}
