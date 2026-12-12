package credentialbroker

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	auditfile "github.com/grauzone-labs/prompt-jail/internal/gateway/audit"
)

func TestAuditFileWarnsOnceAtEachCapacityThreshold(t *testing.T) {
	var warnings bytes.Buffer
	audit, err := OpenAudit(filepath.Join(t.TempDir(), "audit.jsonl"), &warnings)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { audit.Close() })
	audit.usage.CredentialUse.Limit = 128 << 10
	audit.usage.CredentialUse.Bytes = 128*1024*4/5 - 1
	for range 120 {
		err := audit.record(auditEvent{Event: auditCredentialUse, Destination: "https://github.com/team/project.git"})
		if err != nil && !errors.Is(err, errAuditAllowanceFull) {
			t.Fatal(err)
		}
	}
	for _, warning := range []string{"credential use is at least 80% used", "credential use is full"} {
		if strings.Count(warnings.String(), warning) != 1 {
			t.Errorf("expected exactly one %q warning", warning)
		}
	}
	if !strings.Contains(warnings.String(), "bytes remain before the reserve") {
		t.Error("capacity warning omitted remaining space")
	}
	if strings.Contains(warnings.String(), "project.git") {
		t.Fatal("an audit warning contained request data")
	}
}

type auditAppendFault struct {
	partialWrite bool
	failedRepair bool
	failedSync   bool
	synced       bool
	truncated    bool
}

func (f *auditAppendFault) Write(line []byte) (int, error) {
	if f.partialWrite {
		return len(line) - 1, io.ErrShortWrite
	}
	return len(line), nil
}

func (f *auditAppendFault) Truncate(int64) error {
	f.truncated = true
	if f.failedRepair {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func (f *auditAppendFault) Sync() error {
	f.synced = true
	if f.failedSync {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func TestAuditFileStopsAfterUnrepairableWrites(t *testing.T) {
	for _, tt := range []struct {
		name  string
		fault auditAppendFault
		want  error
	}{
		{name: "sync failed", fault: auditAppendFault{failedSync: true}, want: errAuditSyncFailed},
		{name: "partial write and repair failed", fault: auditAppendFault{partialWrite: true, failedRepair: true}, want: errAuditRepairFailed},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "audit.jsonl")
			var warnings bytes.Buffer
			audit, err := OpenAudit(path, &warnings)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { audit.Close() })
			if err := audit.appendLine(&tt.fault, []byte("{}\n"), &audit.usage.CredentialUse); err == nil {
				t.Fatal("broken audit append was accepted")
			}
			if tt.fault.failedSync && !tt.fault.synced {
				t.Fatal("append did not sync the audit event")
			}
			if !tt.fault.truncated || audit.usage.CredentialUse.Bytes != 0 {
				t.Fatal("failed audit event was kept or counted")
			}
			if err := audit.record(auditEvent{Event: auditCredentialUse}); !errors.Is(err, tt.want) {
				t.Fatalf("audit still accepted events after a failed append: %v", err)
			}
			_ = audit.record(auditEvent{Event: auditCredentialUse})
			if strings.Count(warnings.String(), tt.want.Error()) != 1 {
				t.Errorf("missing or repeated runtime fault warning: %q", warnings.String())
			}
			if audit.status().Problem != tt.want.Error() {
				t.Fatal("failed audit file was not reported in status")
			}
		})
	}
}

func TestAuditFileRetriesUnconfirmedDirectorySyncBeforeWriting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	audit, err := OpenAudit(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { audit.Close() })
	// A rename can succeed even when the subsequent directory sync fails.
	audit.directorySyncPending = true
	err = audit.retryDirectorySync(func(name string) error {
		if name != path {
			t.Errorf("sync path = %q, want %q", name, path)
		}
		return io.ErrUnexpectedEOF
	})
	if !errors.Is(err, errAuditDirectorySync) || !audit.status().DirectorySyncPending {
		t.Fatalf("failed directory sync was treated as durable: %v", err)
	}
	if err := audit.record(auditEvent{Event: auditCredentialUse}); err != nil {
		t.Fatalf("record did not recover once a directory sync succeeded: %v", err)
	}
	if status := audit.status(); status.DirectorySyncPending || status.CredentialUse.Bytes == 0 {
		t.Fatalf("successful retry did not resume audit logging: %+v", status)
	}
}

func TestAuditFileKeepsExhaustionAfterAnInterruptedAppend(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	const line = "{\"version\":1,\"event\":\"git-credential-use\"}\n"
	history := strings.Repeat(line, (AuditCredentialUseLimit-auditMarkerReserve)/len(line))
	if err := os.WriteFile(path, []byte(history), 0o600); err != nil {
		t.Fatal(err)
	}
	audit, err := OpenAudit(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	event := auditEvent{Event: auditCredentialUse, Destination: "https://github.com/team/project.git"}
	if err := audit.record(event); !errors.Is(err, errAuditAllowanceFull) {
		t.Fatalf("record at capacity: %v", err)
	}
	if err := audit.Close(); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	marker, ok := strings.CutPrefix(string(saved), history)
	if !ok || !strings.Contains(marker, `"event":"git-audit-allowance-full"`) ||
		!strings.Contains(marker, `"allowance":"credential-use"`) {
		t.Fatal("the recorded history or credential-use capacity marker is missing")
	}
	if err := os.WriteFile(path, append(saved, '{'), 0o600); err != nil {
		t.Fatal(err)
	}
	audit, err = OpenAudit(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { audit.Close() })
	status := audit.status()
	if !status.CredentialUse.Exhausted || status.CredentialUse.Bytes != int64(len(saved)) ||
		status.DestinationRefusals.Exhausted || status.OtherRefusals.Exhausted {
		t.Errorf("audit status did not recover the marker: %+v", status)
	}
	if err := audit.record(event); !errors.Is(err, errAuditAllowanceFull) {
		t.Fatalf("record after reopening at capacity: %v", err)
	}
	if reopened, err := os.ReadFile(path); err != nil || string(reopened) != string(saved) {
		t.Fatal("reopening changed complete audit records")
	}
	if err := audit.record(auditEvent{Event: auditDestinationRefusal}); err != nil {
		t.Fatalf("a different allowance could not append: %v", err)
	}
}

func TestAuditFileRefusesLinksAndConcurrentWriters(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.jsonl")
	audit, err := OpenAudit(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { audit.Close() })

	if second, err := OpenAudit(path, nil); err == nil {
		second.Close()
		t.Fatal("opened a concurrent writer")
	} else if !strings.Contains(err.Error(), "another gateway") {
		t.Errorf("lock error gives no recovery hint: %v", err)
	}
	if err := audit.Close(); err != nil {
		t.Fatal(err)
	}

	alias := filepath.Join(dir, "link")
	if err := os.Symlink(path, alias); err != nil {
		t.Fatal(err)
	}
	if second, err := OpenAudit(alias, nil); err == nil {
		second.Close()
		t.Fatal("opened a writer through a symbolic link")
	} else if !strings.Contains(err.Error(), "symbolic link") {
		t.Errorf("unexpected link diagnostic: %v", err)
	}
	if missing, err := OpenAudit(filepath.Join(dir, "absent", "audit.jsonl"), nil); err == nil {
		missing.Close()
		t.Fatal("opened a file in a missing directory")
	} else if !strings.Contains(err.Error(), "directory does not exist") {
		t.Errorf("unexpected missing directory diagnostic: %v", err)
	}
}

func TestAuditFileExplainsWhyRotationNeedsDirectoryWriteAccess(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write to a read-only directory")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.jsonl")
	audit, err := OpenAudit(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { audit.Close() })
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	if _, err := audit.rotate(); !errors.Is(err, auditfile.ErrReadOnly) {
		t.Fatalf("rotation error = %v, want the writable directory diagnostic", err)
	}
	if err := audit.record(auditEvent{Event: auditCredentialUse}); err != nil {
		t.Fatalf("rotation failure disturbed the active audit file: %v", err)
	}
}

func TestAuditFileDetectsMovedActiveFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	var warnings bytes.Buffer
	audit, err := OpenAudit(path, &warnings)
	if err != nil {
		t.Fatal(err)
	}
	defer audit.Close()
	moved := path + ".moved"
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	event := auditEvent{Event: auditCredentialUse}
	for range 2 {
		if err := audit.record(event); !errors.Is(err, auditfile.ErrMoved) || !audit.status().Moved {
			t.Fatalf("moved audit file went undetected: %v", err)
		}
	}
	if strings.Count(warnings.String(), "moved or deleted") != 1 {
		t.Fatalf("missing or repeated runtime warning: %q", warnings.String())
	}
	if err := os.WriteFile(path, []byte("unrelated"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := audit.rotate(); !errors.Is(err, auditfile.ErrMoved) {
		t.Fatalf("rotation did not identify the replacement: %v", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "unrelated" {
		t.Fatal("rotation changed an unrelated replacement")
	}
	if err := os.Rename(moved, path); err != nil {
		t.Fatal(err)
	}
	if err := audit.record(event); err != nil || audit.status().Moved {
		t.Fatalf("restoring the audit file did not recover it: %v", err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := audit.record(event); !errors.Is(err, auditfile.ErrMoved) || strings.Count(warnings.String(), "moved or deleted") != 2 {
		t.Fatal("a second incident did not trigger a new warning")
	}
	if _, err := audit.rotate(); err != nil {
		t.Fatalf("could not recover after deletion: %v", err)
	}
	if previous, err := os.ReadFile(path + ".previous"); err != nil || !bytes.Equal(previous, before) {
		t.Fatal("rotation failed to recover the deleted audit records")
	}
	if err := audit.record(event); err != nil || audit.status().Moved || !audit.status().ArchivePending {
		t.Fatalf("audit did not resume after recovery: %v", err)
	}
	if err := os.Remove(path + ".previous"); err != nil || audit.status().ArchivePending {
		t.Fatal("status did not reflect archive collection")
	}
}

func TestAuditClosePreservesBlockedRequestCounts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	audit, err := OpenAudit(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	audit.usage.DestinationRefusals.Limit = auditMarkerReserve
	for range 3 {
		if err := audit.record(auditEvent{Event: auditDestinationRefusal, Destination: "https://github.com/other/project"}); !errors.Is(err, errAuditAllowanceFull) {
			t.Fatalf("expected a full allowance: %v", err)
		}
	}
	if err := audit.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(data, []byte(`"blockedRequests":3`)) || !bytes.Contains(data, []byte(`"count":3`)) {
		t.Fatalf("missing shutdown summary: %s (%v)", data, err)
	}
	reopened, err := OpenAudit(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if status := reopened.status(); !status.DestinationRefusals.Exhausted || status.DestinationRefusals.BlockedRequests != 0 || status.Problem != "" {
		t.Fatalf("reopened status = %+v", status)
	}
}

func TestAuditRotationPreservesBoundedCapacitySummary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	audit, err := OpenAudit(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer audit.Close()
	audit.usage.DestinationRefusals.Limit = auditMarkerReserve
	refuse := func(repo string) {
		t.Helper()
		err := audit.record(auditEvent{Event: auditDestinationRefusal, Destination: "https://github.com/other/" + repo})
		if !errors.Is(err, errAuditAllowanceFull) {
			t.Fatalf("refusal at capacity: %v", err)
		}
	}
	for _, repo := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "d", "i"} {
		refuse(repo)
	}
	before := audit.status()
	recent := before.DestinationRefusals.RecentDestinations
	if len(recent) != 8 || recent[0].Destination != "https://github.com/other/i" || recent[0].Count != 2 || recent[1].Count != 2 {
		t.Fatalf("unexpected recent destinations: %+v", recent)
	}
	refuse("j")
	if recent[0].Destination != "https://github.com/other/i" {
		t.Fatal("later request changed an existing status snapshot")
	}
	if err := os.WriteFile(path+".previous", []byte("occupied"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := audit.rotate(); !errors.Is(err, auditfile.ErrArchiveExists) || audit.status().DestinationRefusals.BlockedRequests != 12 {
		t.Fatal("failed rotation lost the blocked requests")
	}
	if err := os.Remove(path + ".previous"); err != nil {
		t.Fatal(err)
	}
	if _, err := audit.rotate(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var summary auditEvent
	if err := json.Unmarshal(data, &summary); err != nil || summary.Event != "git-audit-capacity-summary" ||
		summary.Allowance != destinationRefusals || summary.BlockedRequests != 12 || len(summary.RecentDestinations) != 8 ||
		summary.RecentDestinations[0].Destination != "https://github.com/other/j" {
		t.Fatalf("invalid summary: %s (%v)", data, err)
	}
	checkFresh := func(a *AuditFile) {
		t.Helper()
		usage := a.status().DestinationRefusals
		if usage.Bytes != int64(len(data)) || usage.BlockedRequests != 0 || usage.Exhausted || len(usage.RecentDestinations) != 0 {
			t.Fatalf("incorrect usage after rotation: %+v", usage)
		}
	}
	checkFresh(audit)
	if err := audit.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenAudit(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	checkFresh(reopened)
}

func TestFullAllowanceWarningChecksArchiveSlot(t *testing.T) {
	var warnings bytes.Buffer
	path := filepath.Join(t.TempDir(), "events")
	a, err := OpenAudit(path, &warnings)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if _, err := a.rotate(); err != nil {
		t.Fatal(err)
	}
	a.usage.OtherRefusals.Limit = auditMarkerReserve
	if err := a.record(auditEvent{Event: auditInvalidRequest}); !errors.Is(err, errAuditAllowanceFull) {
		t.Fatal(err)
	}
	var status bytes.Buffer
	a.status().WriteWarnings(&status)
	if warnings.String() != status.String() || !strings.Contains(status.String(), "move the .previous archive aside, then run broker rotate-audit") {
		t.Fatalf("runtime warning %q and status %q must explain collection first", warnings.String(), status.String())
	}
}

func TestAuditRestoresBlockedCountAfterAbruptStop(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events")
	a, err := OpenAudit(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.usage.DestinationRefusals.Limit = auditMarkerReserve
	for range 5 {
		if err := a.record(auditEvent{Event: auditDestinationRefusal}); !errors.Is(err, errAuditAllowanceFull) {
			t.Fatal(err)
		}
	}
	if err := a.record(auditEvent{Event: auditMissingToken}); err != nil {
		t.Fatal(err)
	}
	// Lose the process without calling AuditFile.Close or saving a summary.
	if err := a.file.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := OpenAudit(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	if got := restarted.status().DestinationRefusals; got.BlockedRequests != 5 || got.CountSyncFailed {
		t.Fatalf("count after abrupt stop: %+v", got)
	}
	if _, err := restarted.rotate(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(data, []byte(`"blockedRequests":5`)) || restarted.status().DestinationRefusals.BlockedRequests != 0 {
		t.Fatalf("rotation did not consume the checkpoint once: %q, %v", data, err)
	}
}

func TestAuditReportsUnavailableCountStorage(t *testing.T) {
	var warnings bytes.Buffer
	a, err := OpenAudit(filepath.Join(t.TempDir(), "events"), &warnings)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.file.Close(); err != nil {
		t.Fatal(err)
	}
	// Inject a checkpoint failure without affecting the host filesystem.
	allowance, _ := a.allowance(auditEvent{Event: auditInvalidRequest})
	for range 2 {
		if err := a.checkpointBlockedRequest(allowance, auditEvent{}); !errors.Is(err, errAuditAllowanceFull) {
			t.Fatal("checkpoint failure must not admit a request")
		}
	}
	if !a.status().OtherRefusals.CountSyncFailed || strings.Count(warnings.String(), "extended attribute") != 1 {
		t.Fatalf("missing or repeated count warning: %q", warnings.String())
	}
}

func TestAuditReportsInterruptedRotationFilesWithoutDeletingThem(t *testing.T) {
	for _, suffix := range []string{".next", ".recovery"} {
		t.Run(suffix, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "git.jsonl")
			leftover := path + suffix
			if err := os.WriteFile(leftover, []byte("only copy"), 0o600); err != nil {
				t.Fatal(err)
			}
			var startup bytes.Buffer
			a, err := OpenAudit(path, &startup)
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			if !a.status().RecoveryPending || !strings.Contains(startup.String(), suffix) {
				t.Fatalf("interrupted rotation not reported: %s", startup.String())
			}
			if _, err := a.rotate(); !errors.Is(err, auditfile.ErrRecoveryPending) {
				t.Fatalf("rotation did not protect interrupted copy: %v", err)
			}
			if data, err := os.ReadFile(leftover); err != nil || string(data) != "only copy" {
				t.Fatalf("recovery data changed: %q, %v", data, err)
			}
			if err := os.Rename(leftover, leftover+".saved"); err != nil {
				t.Fatal(err)
			}
			if _, err := a.rotate(); err != nil || a.status().RecoveryPending {
				t.Fatalf("rotation after collection: %v", err)
			}
		})
	}
}

func TestAuditResultCannotUseReservedSpaceOrCountAsBlocked(t *testing.T) {
	a, err := OpenAudit(filepath.Join(t.TempDir(), "events"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	a.usage.CredentialUse.Limit = auditMarkerReserve
	for _, exhausted := range []bool{false, true} {
		a.usage.CredentialUse.Exhausted = exhausted
		err := a.record(auditEvent{Event: auditCredentialResult, Result: resultGitResponse})
		got := a.status().CredentialUse
		if !errors.Is(err, errAuditAllowanceFull) || got.Bytes != 0 || got.BlockedRequests != 0 || got.Exhausted != exhausted {
			t.Fatalf("optional result changed capacity: %+v, %v", got, err)
		}
	}
}
