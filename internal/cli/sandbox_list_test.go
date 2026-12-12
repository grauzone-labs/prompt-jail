package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
	"github.com/grauzone-labs/prompt-jail/internal/backend/fake"
	"github.com/grauzone-labs/prompt-jail/internal/sandbox"
)

func TestListWithoutAStateStoreShowsNoSandboxesAndCreatesNothing(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("LOCALAPPDATA", os.Getenv("XDG_STATE_HOME"))

	got := execute([]string{"list", "--output", "json", "--dry-run"})

	want := execution{stdout: "{\"sandboxes\":[]}\n"}
	if got != want {
		t.Fatalf("list = %+v, want %+v", got, want)
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("XDG_STATE_HOME"), "prompt-jail")); !os.IsNotExist(err) {
		t.Errorf("list touched the state directory: stat returned %v", err)
	}
}

func TestListExplainsWhichFilenamesCountWhenOnlyABackupExists(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "notes.backup", "sandbox-demo.json.backup.old"} {
		if name != "" {
			if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if got := sandboxCLI(t, dir, nil, "", "list"); got.exitCode != 0 || got.stdout != fmt.Sprintf("No sandboxes are recorded in %q.\n", dir) {
			t.Errorf("unexpected backup advice: %+v", got)
		}
	}
	path := filepath.Join(dir, "sandbox-demo.json.backup")
	if err := os.WriteFile(path, []byte("not an active record"), 0600); err != nil {
		t.Fatal(err)
	}
	plain := sandboxCLI(t, dir, nil, "", "list")
	if plain.exitCode != 0 || !strings.Contains(plain.stdout, "sandbox-<name>.json") || !strings.Contains(plain.stdout, ".backup") {
		t.Errorf("want the filename rule in an empty listing: %+v", plain)
	}
	if got := sandboxCLI(t, dir, nil, "", "list", "--output", "json"); got != (execution{stdout: "{\"sandboxes\":[]}\n"}) {
		t.Errorf("backup appeared as an active record: %+v", got)
	}
}

func TestListExplainsUnknownStatusInJSON(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	id := createTestSandbox(t, dir, adapter)
	for _, tc := range []struct {
		adapter backend.Backend
		reason  string
		detail  string
		message string
		hint    string
	}{
		{nil, "adapter_unavailable", "", "", "Look up identifier"},
		{fake.New("podman"), "status_unverified", "not_found", "", "prompt-jail delete demo"},
		{differentIdentity{adapter}, "status_unverified", "identity_mismatch", "", "Do not delete"},
		{statusFailure{adapter, fmt.Errorf("private diagnostic: %w", os.ErrPermission)}, "status_unverified", "backend_error", "permission denied", "permission denied"},
		{statusFailure{adapter, context.Canceled}, "status_unverified", "backend_error", "The backend cancelled its status check.", "backend cancelled"},
		{statusFailure{adapter, context.DeadlineExceeded}, "status_unverified", "check_timeout", "The status check timed out.", "responding"},
		{statusFailure{adapter, errors.New("private diagnostic")}, "status_unverified", "backend_error", "no public diagnostic available",
			fmt.Sprintf("The backend gave no details. Check access to podman and look up identifier %s in the backend logs.", id)},
		{statusFailure{adapter, fallbackTextDiagnostic{}}, "status_unverified", "backend_error", "no public diagnostic available", "no public diagnostic available"},
		{statusFailure{adapter, safeDiagnostic{}}, "status_unverified", "backend_error", "backend offline\nretry.", `backend offline\nretry.`},
	} {
		got := sandboxCLI(t, dir, tc.adapter, "", "list", "--output", "json")
		detail := ""
		if tc.detail != "" {
			detail = fmt.Sprintf(`,"status_detail":%q`, tc.detail)
		}
		if tc.message != "" {
			detail += fmt.Sprintf(`,"status_message":%q`, tc.message)
		}
		if tc.adapter == nil {
			lookup := fmt.Sprintf(`Look up identifier %q on backend "podman". Check that the name label stores the sandbox name "demo". If needed, ask the backend administrator for the label keys.`, id)
			detail += fmt.Sprintf(`,"adapter_problem":"missing","adapter_message":%q`, `The adapter for backend "podman" is unavailable in this build. `+lookup)
		}
		want := fmt.Sprintf(`{"sandboxes":[{"name":"demo","id":%q,"backend":"podman","status":"unknown","status_reason":%q%s}]}`+"\n", id, tc.reason, detail)
		if got != (execution{stdout: want}) {
			t.Errorf("list = %+v, want %s", got, want)
		}
		plain := sandboxCLI(t, dir, tc.adapter, "", "list")
		if tc.adapter == nil {
			_, guidance, _ := strings.Cut(plain.stdout, "\n\n")
			for _, line := range strings.Split(guidance, "\n") {
				if len(line) > 80 {
					t.Errorf("long single-row hint: %s", line)
				}
			}
			if !strings.Contains(strings.Join(strings.Fields(guidance), " "), fmt.Sprintf(`Look up identifier %q on backend "podman"`, id)) {
				t.Errorf("missing backend lookup: %s", guidance)
			}
		}
		if explainsName := strings.Contains(plain.stdout, "name label stores the sandbox name"); explainsName != (tc.adapter == nil) {
			t.Errorf("explain the name label only for a missing adapter: %s", plain.stdout)
		}
		if (tc.detail == "backend_error" || tc.detail == "check_timeout") && (!strings.HasSuffix(plain.stdout, ".\n") || !strings.Contains(plain.stdout, `"prompt-jail list"`)) {
			t.Errorf("missing next step or punctuation: %q", plain.stdout)
		}
		if tc.detail == "identity_mismatch" && !strings.Contains(plain.stdout, "trusted backup") {
			t.Errorf("missing recovery guidance for a mismatched record: %q", plain.stdout)
		}
		if failure, ok := tc.adapter.(statusFailure); ok {
			if _, public := failure.err.(backend.PublicDiagnostic); public && (strings.Contains(plain.stdout, "retry..") || strings.Contains(plain.stdout, "backend logs")) {
				t.Errorf("want the public diagnostic without extra punctuation or fallback advice: %q", plain.stdout)
			}
		}
		if plain.exitCode != 0 || !strings.Contains(plain.stdout, tc.hint) || strings.Contains(plain.stdout, "private diagnostic") {
			t.Errorf("list for %s = %+v, want %q", tc.reason, plain, tc.hint)
		}
	}
}

type statusFailure struct {
	backend.Backend
	err error
}

func (b statusFailure) Status(context.Context, backend.ID) (backend.Status, error) {
	return backend.Status{}, b.err
}

// An adapter can legitimately provide the same text as the local fallback.
type fallbackTextDiagnostic struct{}

func (fallbackTextDiagnostic) Error() string         { return "private diagnostic" }
func (fallbackTextDiagnostic) PublicMessage() string { return "no public diagnostic available" }

type safeDiagnostic struct{}

func (safeDiagnostic) Error() string         { return "private diagnostic" }
func (safeDiagnostic) PublicMessage() string { return "backend offline\nretry." }

type countingDiagnostic struct {
	safeDiagnostic
	calls int
}

func (d *countingDiagnostic) PublicMessage() string {
	d.calls++
	return d.safeDiagnostic.PublicMessage()
}

func TestListReadsEachPublicDiagnosticOnce(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	createTestSandbox(t, dir, adapter)
	diagnostic := &countingDiagnostic{}
	got := sandboxCLI(t, dir, statusFailure{adapter, diagnostic}, "", "list", "--output", "json")
	if diagnostic.calls != 1 || !strings.Contains(got.stdout, "backend offline") {
		t.Errorf("public diagnostic read %d times: %+v", diagnostic.calls, got)
	}
}

func TestListReportsThePathAndReasonWhenAStateRecordIsInvalid(t *testing.T) {
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	if err := os.Mkdir(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ file, record, hint string }{
		{"sandbox-demo.json", `{"name":"demo","id":"demo-id","backend":"podman","schema_version":2}`, "Try a newer build"},
		{"sandbox-demo.json", `{"name":"demo","id":"demo-id","backend":"podman"}`, "Restore an intact record"},
		{"sandbox-demo.json", `{"name":`, "Restore an intact record"},
		{"sandbox-demo.json", `{}`, "schema_version, name, id and backend"},
		{"sandbox-demo.json", "garbage", "The record is not valid JSON"},
		{"sandbox-demo.json", `{"name":true}`, `Field "name" must be a string`},
		{"sandbox-demo.json", `{"name":"demo","id":"demo-id","backend":"","schema_version":1}`, "Restore an intact record"},
		{"sandbox-Bad.json", `{}`, "Restore an intact record"},
	} {
		path := filepath.Join(stateDir, tc.file)
		if err := os.WriteFile(path, []byte(tc.record), 0600); err != nil {
			t.Fatal(err)
		}
		got := sandboxCLI(t, stateDir, nil, "", "list")
		if got.exitCode != 1 || got.stdout != "" || !strings.Contains(got.stderr, fmt.Sprintf("%q", path)) || !strings.Contains(got.stderr, tc.hint) {
			t.Errorf("list with invalid record %s = %+v, want the record path and %q", tc.record, got, tc.hint)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}

func TestListBoundsDiagnosticsForDamagedFields(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	createTestSandbox(t, dir, fake.New("podman"))
	for _, field := range []string{"name", "id", "backend"} {
		t.Run(field, func(t *testing.T) {
			fields := map[string]any{"name": "broken", "id": "test", "backend": "podman", "schema_version": 1}
			fields[field] = strings.Repeat("x", 3000)
			data, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "sandbox-broken.json")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			got := sandboxCLI(t, dir, nil, "", "list", "--output", "json")
			var report struct {
				Errors []struct{ Path, Kind, Message string } `json:"record_errors"`
			}
			if err := json.Unmarshal([]byte(got.stdout), &report); err != nil || got.exitCode != 0 || len(report.Errors) != 1 {
				t.Fatalf("want one damaged file alongside the readable record, got exit %d, error %v", got.exitCode, err)
			}
			problem := report.Errors[0]
			if problem.Kind != "damaged" || problem.Path != path || len(problem.Message) > 80 || !strings.Contains(strings.ToLower(problem.Message), field) {
				t.Errorf("want a short diagnostic naming %s, got %d bytes: %.80q", field, len(problem.Message), problem.Message)
			}
		})
	}
}

func TestListShowsReadableSandboxesAlongsideInvalidRecords(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	createTestSandbox(t, dir, adapter)
	path := filepath.Join(dir, "sandbox-broken.json")
	if err := os.WriteFile(path, []byte(`{"name":`), 0600); err != nil {
		t.Fatal(err)
	}
	unsafePath := filepath.Join(dir, "sandbox-unsafe.json")
	if err := os.WriteFile(unsafePath, []byte(`{"schema_version":1,"name":"bad\n\u001b[2J"}`), 0600); err != nil {
		t.Fatal(err)
	}
	newer := filepath.Join(dir, "sandbox-newer.json")
	if err := os.WriteFile(newer, []byte(`{"schema_version":7}`), 0600); err != nil {
		t.Fatal(err)
	}
	quotedPath := fmt.Sprintf("%q", path)

	got := sandboxCLI(t, dir, adapter, "", "list", "--output", "json")
	if got.exitCode != 0 || got.stderr != "" {
		t.Fatalf("list = %+v, want a result with the readable record", got)
	}
	var report struct {
		Sandboxes []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"sandboxes"`
		RecordErrors []struct{ Path, Kind, Message string } `json:"record_errors"`
		RecordAdvice string                                 `json:"record_advice"`
	}
	if err := json.Unmarshal([]byte(got.stdout), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Sandboxes) != 1 || report.Sandboxes[0].Name != "demo" || report.Sandboxes[0].Status != "stopped" {
		t.Errorf("sandboxes = %+v, want the stopped sandbox demo", report.Sandboxes)
	}
	if len(report.RecordErrors) != 3 {
		t.Fatalf("record_errors = %+v, want three skipped records", report.RecordErrors)
	}
	for i, path := range []string{path, newer, unsafePath} {
		want := "damaged"
		if path == newer {
			want = "unsupported_version"
		}
		problem := report.RecordErrors[i]
		if path == newer && (!strings.Contains(problem.Message, "Keep the record in place") || !strings.Contains(problem.Message, "Do not edit the schema version")) {
			t.Errorf("missing version guidance: %+v", problem)
		}
		if problem.Path != path || problem.Kind != want || !strings.HasSuffix(problem.Message, ".") || !startsWithCapital(problem.Message) {
			t.Errorf("record error = %+v, want path %q and kind %s", problem, path, want)
		}
	}
	if strings.Contains(report.RecordAdvice, "in text") || !strings.Contains(report.RecordAdvice, `kind "damaged"`) {
		t.Errorf("repair guidance should exclude newer schema versions: %q", report.RecordAdvice)
	}
	if !strings.Contains(report.RecordAdvice, "Wait for any sandbox changes to finish") || !strings.HasSuffix(report.RecordAdvice, ".") {
		t.Errorf("want complete advice for each affected sandbox, got %q", report.RecordAdvice)
	}
	if !strings.Contains(report.RecordAdvice, "trusted backup") || strings.Count(got.stdout, "trusted backup") != 1 {
		t.Errorf("want one shared recovery hint, got %s", got.stdout)
	}

	plain := sandboxCLI(t, dir, adapter, "", "list")
	if plain.exitCode != 0 || plain.stderr != "" || !strings.Contains(plain.stdout, "demo") ||
		!strings.Contains(plain.stdout, "Skipped sandbox records") || !strings.Contains(plain.stdout, quotedPath) {
		t.Errorf("list = %+v, want the readable sandbox and a skipped-record warning", plain)
	}
	if !strings.Contains(plain.stdout, `bad\n\x1b[2J`) || strings.Contains(plain.stdout, "\x1b") {
		t.Errorf("list = %q, want escaped control characters in the skipped record", plain.stdout)
	}
	if strings.Contains(plain.stdout, `kind "damaged"`) || !strings.Contains(plain.stdout, `Follow these steps for files marked "Damaged record".`) {
		t.Errorf("text and JSON should give the same recovery advice: %q", plain.stdout)
	}
	if !strings.Contains(plain.stdout, "filename") || strings.Count(plain.stdout, "check the backend") != 1 || !strings.Contains(plain.stdout, "move the damaged record") {
		t.Errorf("list = %q, want recovery steps without a backup", plain.stdout)
	}
	if !strings.Contains(plain.stdout, "\n  Restore an intact record from a trusted backup if possible.") || !strings.Contains(plain.stdout, "\n  Otherwise, check the backend") {
		t.Errorf("show recovery steps on separate lines: %q", plain.stdout)
	}
	for _, advice := range []string{report.RecordAdvice, plain.stdout} {
		for _, step := range []string{
			"Do not delete the original file",
			"name and identifier labels",
			"cannot identify the sandbox or verify it is gone, leave the file",
			"Only if both checks pass, move the damaged record outside the state directory",
			"no volume reference",
		} {
			if strings.Count(advice, step) != 1 {
				t.Errorf("want %q once for all damaged records: %s", step, advice)
			}
		}
	}
	if strings.Contains(plain.stdout, "before retrying") {
		t.Errorf("list = %q, a partial result needs no retry", plain.stdout)
	}
}

func TestListReportsEachUnreadableRecordOnItsOwnLine(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(dir, "sandbox-first.json")
	second := filepath.Join(dir, "sandbox-second.json")
	var details string
	for _, path := range []string{first, second} {
		if err := os.WriteFile(path, []byte(`{"schema_version":7}`), 0600); err != nil {
			t.Fatal(err)
		}
		details += fmt.Sprintf("  Unsupported version: %q\n    Unsupported schema version 7.\n    Keep the record in place. Do not edit the schema version. Try a newer build.\n", path)
	}
	for _, format := range []string{"text", "json"} {
		got := sandboxCLI(t, dir, nil, "", "list", "--output", format)
		want := "Skipped sandbox records:\n" + details + "\nprompt-jail: [no_readable_records] could not read any sandbox records.\n"
		if got != (execution{exitCode: 1, stderr: want}) {
			t.Errorf("list --output %s = %+v, want exit 1 and stderr %q", format, got, want)
		}
	}
}

func TestListIdentifiesWhyEachStatusIsUnknown(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, adapter := range map[string]string{"alpha": "podman", "beta": "proxmox"} {
		path := filepath.Join(dir, "sandbox-"+name+".json")
		record := fmt.Sprintf(`{"schema_version":1,"name":%q,"id":%q,"backend":%q}`, name, name+"-id", adapter)
		if err := os.WriteFile(path, []byte(record), 0600); err != nil {
			t.Fatal(err)
		}
	}
	got := sandboxCLI(t, dir, fake.New("podman"), "", "list")
	plain := strings.Join(strings.Fields(got.stdout), " ")
	if got.exitCode != 0 || got.stderr != "" ||
		!strings.Contains(plain, "alpha alpha-id podman unknown (sandbox not found)") ||
		!strings.Contains(plain, "beta beta-id proxmox unknown (missing adapter)") {
		t.Errorf("list = %+v, want the reason next to each unknown status", got)
	}

	rows := listedSandboxes(t, sandboxCLI(t, dir, fake.New("podman"), "", "list", "--output", "json"))
	if len(rows) != 2 {
		t.Fatalf("want two rows: %+v", rows)
	}
	if a := rows[0]; a.Name != "alpha" || a.StatusReason != "status_unverified" || a.StatusDetail != "not_found" || a.AdapterProblem != "" {
		t.Errorf("want a failed status check for alpha: %+v", a)
	}
	if b := rows[1]; b.Name != "beta" || b.StatusReason != "adapter_unavailable" || b.AdapterProblem != "missing" || b.StatusDetail != "" {
		t.Errorf("want a missing adapter for beta: %+v", b)
	}
}

func TestListExplainsWhenTheStatePathIsAFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	got := sandboxCLI(t, path, nil, "", "list", "--output", "json")
	checkStoreError(t, got, path, "not_directory")
	if got.exitCode != 1 || got.stdout != "" || strings.Contains(got.stderr, "[no_readable_records]") ||
		!strings.Contains(got.stderr, "Check that the state path and its parents are directories") {
		t.Errorf("list = %+v, want guidance about the state path", got)
	}
}

func TestListRejectsOversizedRecords(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	createTestSandbox(t, dir, adapter)
	path := filepath.Join(dir, "sandbox-large.json")
	record := `{"schema_version":1,"name":"large","id":"large-id","backend":"podman"}` + strings.Repeat(" ", 64<<10)
	if err := os.WriteFile(path, []byte(record), 0600); err != nil {
		t.Fatal(err)
	}
	got := sandboxCLI(t, dir, adapter, "", "list")
	if got.exitCode != 0 || !strings.Contains(got.stdout, "demo") || !strings.Contains(got.stdout, "exceeds 65536 bytes") {
		t.Errorf("list = %+v, want the healthy record and a size warning", got)
	}
}

func checkStoreError(t *testing.T, got execution, path, kind string) {
	t.Helper()
	tag := "[store_unreadable]"
	if kind == "unsafe_directory" {
		tag = "[store_unsafe]"
	}
	if got.exitCode != 1 || got.stdout != "" || !strings.HasSuffix(got.stderr, ".\n") ||
		!strings.HasPrefix(got.stderr, "prompt-jail: "+tag) || strings.Count(got.stderr, "\n") != 1 ||
		(path != "" && !strings.Contains(got.stderr, path)) {
		t.Errorf("want plain store error %s for %q, got %+v", kind, path, got)
	}
}

func TestListBoundsEachStatusRequest(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := fake.New("podman")
	createTestSandbox(t, dir, b)
	got := sandboxCLI(t, dir, requireDeadline{b}, "", "list", "--output", "json")
	if got.exitCode != 0 || !strings.Contains(got.stdout, `"status":"stopped"`) {
		t.Fatalf("want bounded status request, got %+v", got)
	}
}

// Decode the public keys independently of the production JSON tags.
type listedSandboxJSON struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Status         string `json:"status"`
	StatusReason   string `json:"status_reason"`
	StatusDetail   string `json:"status_detail"`
	StatusMessage  string `json:"status_message"`
	AdapterProblem string `json:"adapter_problem"`
	AdapterMessage string `json:"adapter_message"`
}

func listedSandboxes(t *testing.T, got execution) []listedSandboxJSON {
	t.Helper()
	var report struct {
		Sandboxes []listedSandboxJSON `json:"sandboxes"`
	}
	if err := json.Unmarshal([]byte(got.stdout), &report); err != nil || got.exitCode != 0 || got.stderr != "" {
		t.Fatalf("want a successful JSON listing: %+v (%v)", got, err)
	}
	return report.Sandboxes
}

func onlyListedSandbox(t *testing.T, got execution) listedSandboxJSON {
	t.Helper()
	rows := listedSandboxes(t, got)
	if len(rows) != 1 {
		t.Fatalf("want one listed sandbox: %+v", rows)
	}
	return rows[0]
}

func checkSeparateDiagnostics(t *testing.T, row listedSandboxJSON, check, adapter string) {
	t.Helper()
	if !strings.Contains(row.StatusMessage, check) || strings.Contains(row.StatusMessage, adapter) ||
		!strings.Contains(row.AdapterMessage, adapter) || strings.Contains(row.AdapterMessage, check) {
		t.Errorf("want separate status and adapter messages: %+v", row)
	}
}

func TestUnrecognizedBackendRemainsVisibleWhenChecksCannotRun(t *testing.T) {
	for _, detail := range []string{sandbox.DetailBusy, sandbox.DetailLockError, sandbox.DetailCheckSkipped} {
		row := sandbox.Listed{
			Record: sandbox.Record{Name: "demo", Backend: "odd", ID: "first"},
			Status: sandbox.StatusUnknown, StatusReason: sandbox.ReasonAdapterUnavailable,
			StatusDetail: detail, AdapterProblem: sandbox.UnrecognizedBackend, StatusMessage: "Check unavailable.",
		}
		text := (sandboxListResult{Sandboxes: []sandbox.Listed{row}}).text()
		if !strings.Contains(text, "unrecognized backend") || !strings.Contains(text, "prompt-jail backend list") || !strings.Contains(text, "backend administrator") {
			t.Errorf("%s hid the unrecognized backend: %q", detail, text)
		}
		if detail == sandbox.DetailBusy {
			message := listRows([]sandbox.Listed{row})[0].AdapterMessage
			if !strings.Contains(message, "backend administrator") || strings.Contains(message, string(row.ID)) ||
				strings.Contains(text, fmt.Sprintf("%q", row.ID)) {
				t.Errorf("defer the administrator check without quoting the busy identifier: %q, %q", text, message)
			}
		}
	}
}

func TestBusyListingAlsoReportsMissingAdapter(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := fake.New("podman")
	creating := inspectPendingCreate{Backend: b, inspect: func() {
		text := sandboxCLI(t, dir, nil, "", "list")
		if text.exitCode != 0 || !strings.Contains(text.stdout, "missing adapter, lock busy") {
			t.Errorf("text hid a blocker: %+v", text)
		}
		// The warning belongs with this row but need not widen the status column.
		_, afterRow, found := strings.Cut(text.stdout, "missing adapter, lock busy)\n")
		if !found || !strings.HasPrefix(strings.TrimSpace(afterRow), sandbox.BusyIdentifierWarning) {
			t.Errorf("want a warning directly below the busy row: %s", text.stdout)
		}
		warning := strings.Index(text.stdout, "identifier may be out of date")
		recheck := strings.Index(text.stdout, "prompt-jail list")
		if warning < 0 || recheck <= warning || strings.Contains(text.stdout, "Look up identifier") {
			t.Errorf("warn and request a fresh listing without suggesting a stale lookup: %s", text.stdout)
		}
		for _, tc := range []struct {
			adapter backend.Backend
			reason  string
			problem string
		}{
			{nil, "adapter_unavailable", "missing"},
			{b, "status_unverified", ""},
		} {
			row := onlyListedSandbox(t, sandboxCLI(t, dir, tc.adapter, "", "list", "--output", "json"))
			if row.Name != "pending" || row.Status != "unknown" || row.StatusDetail != "busy" ||
				row.StatusReason != tc.reason || row.AdapterProblem != tc.problem {
				t.Errorf("want %s with busy detail and adapter problem %q: %+v", tc.reason, tc.problem, row)
			}
			warning := strings.Index(row.StatusMessage, "identifier may be out of date")
			if warning < 0 || strings.Index(row.StatusMessage, "prompt-jail list") <= warning {
				t.Errorf("warn before explaining how to refresh the identifier: %+v", row)
			}
			if tc.adapter == nil {
				checkSeparateDiagnostics(t, row, "The lock is busy", "unavailable in this build")
				if strings.Contains(row.AdapterMessage, "Look up identifier") || strings.Contains(row.AdapterMessage, "name label") {
					t.Errorf("defer both the lookup and its label explanation while busy: %+v", row)
				}
			} else if row.AdapterMessage != "" {
				t.Errorf("available adapter has a diagnostic: %+v", row)
			}
		}
	}}
	if got := sandboxCLI(t, dir, creating, "", "create", "pending", "--backend", "podman"); got.exitCode != 0 {
		t.Fatal(got)
	}
}

func TestFailedListReportsStayPlainText(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"sandbox-demo.json", "volume-reference.demo.podman.original.json"} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte("{"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"list"}, {"list", "--volume-references"}} {
		plain := sandboxCLI(t, dir, nil, "", args...)
		got := sandboxCLI(t, dir, nil, "", append(args, "--output", "json")...)
		if got != plain || got.exitCode != 1 || got.stdout != "" || !strings.Contains(got.stderr, "[no_readable_records]") || !strings.Contains(got.stderr, "Damaged") {
			t.Errorf("%v: expected the same plain error in both formats, got %+v", args, got)
		}
	}
}

func TestBusyListingAlsoReportsInvalidRegistration(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	creating := inspectPendingCreate{Backend: fake.New("podman"), inspect: func() {
		run := func(args ...string) execution {
			return executeOn(newSandboxTestRoot(dir, map[string]backend.Backend{"podman": fake.New("wrong")}), args)
		}
		row := onlyListedSandbox(t, run("list", "--output", "json"))
		if row.StatusReason != "adapter_unavailable" || row.StatusDetail != "busy" || row.AdapterProblem != "invalid_registration" {
			t.Errorf("missing registration or lock problem: %+v", row)
		}
		checkSeparateDiagnostics(t, row, "The lock is busy", "Invalid adapter registration")
		if got := run("start", "pending", "--dry-run", "--output", "json"); got.exitCode != 0 || !strings.Contains(got.stdout, `"block_codes":["adapter_unavailable","busy"]`) || !strings.Contains(got.stdout, `"adapter_problem":"invalid_registration"`) {
			t.Errorf("preview lost one of its blockers: %+v", got)
		}
		if text := run("list"); !strings.Contains(text.stdout, "invalid adapter registration, lock busy") {
			t.Errorf("hidden registration error: %+v", text)
		}
	}}
	if got := sandboxCLI(t, dir, creating, "", "create", "pending", "--backend", "podman"); got.exitCode != 0 {
		t.Fatal(got)
	}
}

type changeDuringStatus struct {
	backend.Backend
	change func()
}

func (b *changeDuringStatus) Status(ctx context.Context, id backend.ID) (backend.Status, error) {
	if b.change != nil {
		b.change()
		b.change = nil
	}
	return b.Backend.Status(ctx, id)
}

func TestListChecksCurrentIdentifierAfterNameReuse(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := fake.New("podman")
	if got := sandboxCLI(t, dir, b, "", "create", "before", "--backend", "podman"); got.exitCode != 0 {
		t.Fatal(got)
	}
	oldID := createTestSandbox(t, dir, b)
	var newID backend.ID
	adapter := &changeDuringStatus{Backend: b, change: func() {
		if got := sandboxCLI(t, dir, b, "yes\n", "delete", "demo", "--volumes"); got.exitCode != 0 {
			t.Fatal(got)
		}
		newID = createTestSandbox(t, dir, b)
	}}
	got := sandboxCLI(t, dir, adapter, "", "list", "--output", "json")
	var report struct{ Sandboxes []sandbox.Listed }
	if err := json.Unmarshal([]byte(got.stdout), &report); err != nil || len(report.Sandboxes) != 2 || got.exitCode != 0 {
		t.Fatalf("list: %+v, %v", got, err)
	}
	if row := report.Sandboxes[1]; row.ID != newID || row.ID == oldID || row.Status != sandbox.StatusStopped {
		t.Errorf("want the replacement sandbox %s, got %+v", newID, row)
	}
}

func TestListSkipsRecordsRemovedOrDamagedDuringAnEarlierCheck(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := fake.New("podman")
	for _, name := range []string{"before", "damaged", "gone", "healthy"} {
		if got := sandboxCLI(t, dir, b, "", "create", name, "--backend", "podman"); got.exitCode != 0 {
			t.Fatal(got)
		}
	}
	adapter := &changeDuringStatus{Backend: b, change: func() {
		if err := os.WriteFile(filepath.Join(dir, "sandbox-damaged.json"), []byte("{"), 0600); err != nil {
			t.Fatal(err)
		}
		if got := sandboxCLI(t, dir, b, "yes\n", "delete", "gone", "--volumes"); got.exitCode != 0 {
			t.Fatal(got)
		}
	}}
	got := sandboxCLI(t, dir, adapter, "", "list", "--output", "json")
	var report sandboxListResult
	if err := json.Unmarshal([]byte(got.stdout), &report); err != nil || got.exitCode != 0 {
		t.Fatalf("list: %+v, %v", got, err)
	}
	if len(report.Sandboxes) != 2 || report.Sandboxes[0].Name != "before" || report.Sandboxes[1].Name != "healthy" ||
		len(report.RecordErrors) != 1 || report.RecordErrors[0].Kind != sandbox.RecordDamaged || report.RecordAdvice == "" {
		t.Errorf("want the remaining two sandboxes and one damaged record: %s", got.stdout)
	}
}

func TestUnsupportedRecordStaysInPlaceUntilTheBuildSupportsIt(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "sandbox-future.json")
	const data = `{"schema_version":7}`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"start", "stop", "delete"} {
		for _, opts := range [][]string{nil, {"--dry-run"}, {"--dry-run", "--output", "json"}} {
			got := sandboxCLI(t, dir, nil, "", append([]string{action, "future"}, opts...)...)
			msg := got.stdout + got.stderr
			if len(opts) > 0 && opts[len(opts)-1] == "json" {
				var plan lifecycleResult
				if err := json.Unmarshal([]byte(got.stdout), &plan); err != nil {
					t.Fatal(err)
				}
				if plan.BlockReason != "Unsupported schema version 7." ||
					!strings.Contains(strings.Join(plan.BlockDetails, " "), "Do not edit the schema version") {
					t.Errorf("want the version in the reason and recovery in the details: %s", got.stdout)
				}
			}
			if !strings.Contains(msg, "Keep the record in place") || !strings.Contains(msg, "newer build") || strings.Contains(msg, "move the record") {
				t.Errorf("%s %v: %s", action, opts, msg)
			}
		}
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != data {
		t.Fatalf("record changed: %q, %v", got, err)
	}
}

func TestListCommandsOnlySupplementLocalDiagnostics(t *testing.T) {
	local := sandbox.Listed{
		StatusDetail: sandbox.DetailLockError, StatusMessage: "Lock changed.",
		AdapterProblem: sandbox.UnrecognizedBackend, AdapterMessage: "Unknown backend.",
	}
	remote := sandbox.Listed{StatusDetail: sandbox.DetailBackendError, StatusMessage: "Backend response."}
	rows := []sandbox.Listed{local, remote}
	got := listRows(rows)
	if len(got) != 2 || rows[0] != local || got[1] != remote {
		t.Fatalf("changed the original listing or backend message: %+v, %+v", rows, got)
	}
	if !strings.HasPrefix(got[0].StatusMessage, local.StatusMessage) || strings.Count(got[0].StatusMessage, "prompt-jail list --help") != 1 ||
		!strings.HasPrefix(got[0].AdapterMessage, local.AdapterMessage) || strings.Count(got[0].AdapterMessage, "prompt-jail backend list") != 1 {
		t.Errorf("missing or repeated recovery steps: %+v", got[0])
	}
}

func TestListKeepsDistinctLockFailuresWithTheirNames(t *testing.T) {
	rows := []sandbox.Listed{
		{Record: sandbox.Record{Name: "first"}, Status: sandbox.StatusUnknown, StatusDetail: sandbox.DetailLockError, AdapterProblem: sandbox.MissingAdapter, StatusMessage: "Lock changed."},
		{Record: sandbox.Record{Name: "second"}, Status: sandbox.StatusUnknown, StatusDetail: sandbox.DetailLockError, AdapterProblem: sandbox.MissingAdapter, StatusMessage: "Permission denied."},
	}
	text := (sandboxListResult{Sandboxes: rows}).text()
	if !strings.Contains(text, "first (missing adapter, lock check failed)\n  Lock changed.") || !strings.Contains(text, "second (missing adapter, lock check failed)\n  Permission denied.") {
		t.Errorf("lock failures lost their context: %s", text)
	}
}

func TestListGroupsMissingAdapterAdviceWithoutLosingRowDetails(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, key := range map[string]string{"alpha": "podman", "beta": "proxmox", "other": "typo"} {
		body := fmt.Sprintf(`{"schema_version":1,"name":%q,"id":%q,"backend":%q}`, name, name+"-id", key)
		if err := os.WriteFile(filepath.Join(dir, "sandbox-"+name+".json"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	plain := sandboxCLI(t, dir, nil, "", "list")
	if !strings.Contains(plain.stdout, "label keys.\n\nother (unrecognized backend)\n  Check the recorded backend") {
		t.Errorf("separate the shared lookup from advice for the unrecognized backend: %s", plain.stdout)
	}
	for line := range strings.SplitSeq(plain.stdout, "\n") {
		if len(line) > 80 {
			t.Errorf("long advice line: %s", line)
		}
		if strings.Contains(line, "backend administrator") && !strings.HasSuffix(line, ".") {
			t.Errorf("administrator advice split mid-sentence: %q", line)
		}
	}
	text := strings.Join(strings.Fields(plain.stdout), " ")
	for _, want := range []string{
		"alpha alpha-id podman unknown (missing adapter)",
		"beta beta-id proxmox unknown (missing adapter)",
		"other other-id typo unknown (unrecognized backend)",
		"name label is the sandbox name", "must match NAME",
		"each row marked", "recorded backend and verify the name label", "ask the backend administrator for the label keys",
		"verify both labels", `identifier as "other-id"`, `name as "other"`,
	} {
		if plain.exitCode != 0 || strings.Count(text, want) != 1 {
			t.Errorf("want %q once: %s", want, plain.stdout)
		}
	}
	report := sandboxCLI(t, dir, nil, "", "list", "--output", "json")
	rows := listedSandboxes(t, report)
	if len(rows) != 3 {
		t.Fatalf("want three rows: %s", report.stdout)
	}
	for _, row := range rows[:2] {
		if !strings.Contains(row.AdapterMessage, row.Name+"-id") || !strings.Contains(row.AdapterMessage, "label keys") {
			t.Errorf("missing per-row lookup in JSON: %+v", row)
		}
	}
}

func TestListExplainsBusyLocksOnceWithoutHidingOtherAdvice(t *testing.T) {
	rows := []sandbox.Listed{
		{Record: sandbox.Record{Name: "first", Backend: "podman", ID: "first-id"}, Status: sandbox.StatusUnknown, StatusDetail: sandbox.DetailBusy, AdapterProblem: sandbox.MissingAdapter},
		{Record: sandbox.Record{Name: "second"}, Status: sandbox.StatusUnknown, StatusDetail: sandbox.DetailBusy},
		{Record: sandbox.Record{Name: "third"}, Status: sandbox.StatusUnknown, StatusDetail: sandbox.DetailLockError, StatusMessage: "Lock changed."},
		{Record: sandbox.Record{Name: "free", Backend: "podman", ID: "current-id"}, Status: sandbox.StatusUnknown, AdapterProblem: sandbox.MissingAdapter},
	}
	busy := (sandboxListResult{Sandboxes: rows[:2]}).text()
	if strings.Count(busy, "out of date") != 1 || strings.Index(busy, "out of date") > strings.Index(busy, "first-id") ||
		strings.Count(busy, "prompt-jail list") != 1 || !strings.Contains(busy, "second") {
		t.Errorf("warn once before showing a table of busy identifiers: %s", busy)
	}
	text := (sandboxListResult{Sandboxes: rows}).text()
	table, advice, _ := strings.Cut(text, "\n\n")
	if strings.Count(table, "lock busy") != 2 || !strings.Contains(advice, "Rows marked \"lock busy\"\n  Wait for the other command") ||
		strings.Count(advice, "Wait for the other command") != 1 ||
		strings.Count(table, "identifier may be out of date") != 2 || strings.Contains(advice, "first-id") ||
		!strings.Contains(advice, `Look up identifier "current-id"`) ||
		!strings.Contains(advice, "\n\nthird (lock check failed)\n  Lock changed.") ||
		strings.Contains(advice, "second") {
		t.Errorf("want one busy hint, both busy labels and the other guidance: %s", text)
	}
	rows = append(rows, sandbox.Listed{
		Record: sandbox.Record{Name: "other", Backend: "podman", ID: "other-id"},
		Status: sandbox.StatusUnknown, AdapterProblem: sandbox.MissingAdapter,
	})
	grouped := (sandboxListResult{Sandboxes: rows}).text()
	skip := strings.Index(grouped, `Skip rows marked "lock busy"`)
	if skip < 0 || strings.Index(grouped, "look up the identifier") <= skip {
		t.Errorf("exclude busy rows from shared lookups: %s", grouped)
	}
}

func TestListKeepsDistinctLockDiagnosticsThatEscapeAlike(t *testing.T) {
	rows := []sandbox.Listed{
		{Record: sandbox.Record{Name: "first"}, Status: sandbox.StatusUnknown, StatusDetail: sandbox.DetailLockError, StatusMessage: "Lock\nchanged."},
		{Record: sandbox.Record{Name: "second"}, Status: sandbox.StatusUnknown, StatusDetail: sandbox.DetailLockError, StatusMessage: `Lock\nchanged.`},
	}
	text := (sandboxListResult{Sandboxes: rows}).text()
	for _, name := range []string{"first", "second"} {
		if !strings.Contains(text, name+" (lock check failed)\n  "+`Lock\nchanged.`) {
			t.Errorf("distinct diagnostics must keep their sandbox names: %s", text)
		}
	}
}

func TestMissingIdentifierNamesTheFieldWithoutPrintingTheGrammar(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := fake.New("podman")
	createTestSandbox(t, dir, b)
	path := filepath.Join(dir, "sandbox-incomplete.json")
	for _, id := range []string{"", `,"id":""`, `,"id":null`} {
		data := `{"schema_version":1,"name":"incomplete","backend":"podman"` + id + "}"
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"list", "--output", "json"}, {"start", "incomplete"}, {"delete", "incomplete", "--dry-run", "--output", "json"}} {
			got := sandboxCLI(t, dir, b, "", args...)
			msg := got.stdout + got.stderr
			wantExit := 0
			if args[0] == "start" {
				wantExit = 1
			}
			if got.exitCode != wantExit || !strings.Contains(msg, "identifier (id) is missing") || strings.Contains(msg, "lowercase letters") ||
				!strings.Contains(msg, "trusted backup") || strings.Contains(msg, "[y/N]") {
				t.Errorf("%v: want a short reason and recovery steps: %+v", args, got)
			}
		}
	}
}

func TestUnrecognizedBackendListsLongLabelValuesSeparately(t *testing.T) {
	id, name := strings.Repeat("i", 40), strings.Repeat("n", 40)
	row := sandbox.Listed{
		Record: sandbox.Record{Name: backend.SandboxName(name), ID: backend.ID(id), Backend: "typo"},
		Status: sandbox.StatusUnknown, AdapterProblem: sandbox.UnrecognizedBackend,
	}
	text := (sandboxListResult{Sandboxes: []sandbox.Listed{row}}).text()
	_, advice, found := strings.Cut(text, "\n\n")
	if !found || !strings.Contains(advice, id) || !strings.Contains(advice, name) {
		t.Fatalf("missing label values: %s", text)
	}
	for line := range strings.SplitSeq(advice, "\n") {
		if len(line) > 80 {
			t.Errorf("long advice line: %s", line)
		}
	}
}
