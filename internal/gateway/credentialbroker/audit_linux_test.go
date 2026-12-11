package credentialbroker_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/grauzone-labs/prompt-jail/internal/gateway/credentialbroker"
)

func TestAuditFilePreservesRecordsAtItsLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(credentialbroker.AuditFileLimit - 1); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	for _, wantWrite := range []bool{true, false} {
		audit, err := credentialbroker.OpenAudit(path)
		if err != nil {
			t.Fatal(err)
		}
		n, writeErr := audit.Write([]byte("\n"))
		if err := audit.Close(); err != nil {
			t.Fatal(err)
		}
		if wantWrite && (n != 1 || writeErr != nil) || !wantWrite && (n != 0 || writeErr == nil) {
			t.Errorf("write with space available %v returned (%d, %v)", wantWrite, n, writeErr)
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != credentialbroker.AuditFileLimit {
		t.Errorf("final file size = %d, want %d", info.Size(), credentialbroker.AuditFileLimit)
	}
}

func TestAuditFileRefusesLinksAndConcurrentWriters(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.jsonl")
	audit, err := credentialbroker.OpenAudit(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { audit.Close() })

	if second, err := credentialbroker.OpenAudit(path); err == nil {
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
	if second, err := credentialbroker.OpenAudit(alias); err == nil {
		second.Close()
		t.Fatal("opened a writer through a symbolic link")
	}
}
