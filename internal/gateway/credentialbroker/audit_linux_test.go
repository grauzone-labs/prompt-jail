package credentialbroker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAuditFilePreservesRecordsAtItsLimitAfterReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	const line = "{\"event\":\"git-credential-use\"}\n"
	history := strings.Repeat(line, AuditCredentialUseLimit/len(line))
	if err := os.WriteFile(path, []byte(history), 0o600); err != nil {
		t.Fatal(err)
	}
	audit, err := OpenAudit(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := audit.record(auditEvent{Event: auditCredentialUse}); err == nil {
		t.Error("recorded credential use after its allowance was exhausted")
	}
	if err := audit.Close(); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(saved) != history {
		t.Error("audit history changed after the limit was reached")
	}
}

func TestAuditFileKeepsSuppressionAfterAnInterruptedAppend(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	const marker = "{\"event\":\"git-refusals-suppressed\"}\n"
	if err := os.WriteFile(path, []byte(marker+"{"), 0o600); err != nil {
		t.Fatal(err)
	}
	audit, err := OpenAudit(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { audit.Close() })
	status := audit.status()
	if !status.OtherRefusals.Suppressed || status.DestinationRefusals.Suppressed ||
		status.RefusalBytes != int64(len(marker)) {
		t.Errorf("audit status did not recover the marker: %+v", status)
	}
	if err := audit.record(auditEvent{Event: "git-refused-invalid"}); err != nil {
		t.Fatal(err)
	}
	if saved, err := os.ReadFile(path); err != nil || string(saved) != marker {
		t.Fatal("restart changed complete events or appended a suppressed refusal")
	}
	if err := audit.record(auditEvent{Event: auditCredentialUse}); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	events, ok := strings.CutPrefix(string(saved), marker)
	if !ok || !strings.Contains(events, `"event":"git-credential-use"`) {
		t.Error("credential-use audit did not resume after recovery")
	}
}

func TestAuditFileSummarizesSuppressedRefusalsOnClose(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	const marker = "{\"version\":1,\"event\":\"git-refusals-suppressed\",\"allowance\":\"destination-refusals\"}\n"
	if err := os.WriteFile(path, []byte(marker), 0o600); err != nil {
		t.Fatal(err)
	}
	audit, err := OpenAudit(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { audit.Close() })
	for _, scope := range []refusalScope{
		{Host: "one.example", Organisation: "alpha"},
		{Host: "one.example", Organisation: "beta"},
		{Host: "two.example", Organisation: "alpha"},
		{Host: "three.example", Organisation: "alpha"},
		{Host: "one.example", Organisation: "beta"},
	} {
		if err := audit.record(auditEvent{Event: auditDestinationRefusal, sampleScope: scope}); err != nil {
			t.Fatal(err)
		}
	}
	if err := audit.Close(); err != nil {
		t.Fatal(err)
	}
	lines, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	result, ok := strings.CutPrefix(string(lines), marker)
	if !ok {
		t.Fatal("the original suppression marker was changed")
	}
	for _, want := range []string{
		`"event":"git-refusals-summary"`,
		`"version":1`,
		`"allowance":"destination-refusals"`,
		`"count":5`,
		`"first":`,
		`"last":`,
		`"scopes":[{"host":"two.example","organisation":"alpha"},{"host":"three.example","organisation":"alpha"},{"host":"one.example","organisation":"beta"}]`,
	} {
		if !strings.Contains(result, want) {
			t.Errorf("suppression summary is missing %s", want)
		}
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
