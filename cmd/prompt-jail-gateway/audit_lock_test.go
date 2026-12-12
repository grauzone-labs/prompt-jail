//go:build unix && !aix

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestAuditEventFileRefusesASecondWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	first, err := openAuditEvents(path)
	if err != nil {
		t.Fatal(err)
	}
	checkCompetingOpenAndCloseOwner(t, first)
	next, err := openAuditEvents(path)
	if err != nil {
		t.Fatalf("reopen after the first writer closed: %v", err)
	}
	next.Close()
}

func TestAuditEventFileLocksBeforeCheckingTheLastRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	owner, err := openAuditEvents(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Write([]byte("{")); err != nil {
		owner.Close()
		t.Fatal(err)
	}
	// A partial record is only evidence of a failed append once the
	// previous owner has finished writing and released the lock.
	checkCompetingOpenAndCloseOwner(t, owner)
	if file, err := openAuditEvents(path); err == nil {
		file.Close()
		t.Fatal("opened an incomplete record after the owner closed")
	} else if !strings.Contains(err.Error(), "no final newline") {
		t.Errorf("reopen after close = %v, want the missing newline", err)
	}
}

func checkCompetingOpenAndCloseOwner(t *testing.T, owner *auditEventFile) {
	t.Helper()
	defer func() {
		if err := owner.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	path := owner.Name()
	// A second gateway must fail at startup without waiting for the owner.
	result := make(chan error, 1)
	go func() {
		second, err := openAuditEvents(path)
		if err == nil {
			second.Close()
		}
		result <- err
	}()
	select {
	case err := <-result:
		if err == nil || !strings.Contains(err.Error(), "already in use") || !strings.Contains(err.Error(), path) {
			t.Errorf("second open = %v, want the file name and an explanation that it is already in use", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second open waited for the owner to close the audit file")
	}
}

func TestAuditLockErrorExplainsUnavailableLocking(t *testing.T) {
	for _, cause := range []error{unix.EOPNOTSUPP, unix.ENOTSUP, unix.ENOLCK} {
		err := auditLockError("events.jsonl", cause)
		if !errors.Is(err, cause) || !strings.Contains(err.Error(), "events.jsonl") ||
			!strings.Contains(err.Error(), "filesystem that supports flock") {
			t.Errorf("error for %v = %q, want path, cause and filesystem advice", cause, err)
		}
	}
}
