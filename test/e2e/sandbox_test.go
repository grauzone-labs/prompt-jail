package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLifecycleDryRunsUseTheShippedProgramAndLeaveTheStateStoreAlone(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", dir)
	t.Setenv("LOCALAPPDATA", dir)

	const missing = `no sandbox named "demo" is recorded on this workstation. Run "prompt-jail list" to see your records`
	const unavailable = `the adapter for backend "podman" is unavailable in this build. This prompt-jail build can only preview creation`
	for _, tc := range []struct {
		args    []string
		json    string
		text    string
		blocker string
	}{
		{[]string{"create", "demo", "--backend", "podman"}, `{"action":"create","dry_run":true,"name":"demo","backend":"podman","block_reason":%q}`, "create sandbox demo on backend podman", unavailable},
		{[]string{"start", "demo"}, `{"action":"start","dry_run":true,"name":"demo","block_reason":%q}`, "start sandbox demo", missing},
		{[]string{"stop", "demo"}, `{"action":"stop","dry_run":true,"name":"demo","block_reason":%q}`, "stop sandbox demo", missing},
		{[]string{"delete", "demo"}, `{"action":"delete","dry_run":true,"name":"demo","block_reason":%q,"remove_volumes":false}`, "delete sandbox demo and keep its volumes", missing},
		{[]string{"delete", "demo", "--volumes"}, `{"action":"delete","dry_run":true,"name":"demo","block_reason":%q,"remove_volumes":true}`, "delete sandbox demo and remove its volumes", missing},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			help := promptJail(t, tc.args[0], "--help")
			if help.exitCode != 0 || !strings.Contains(help.stdout, "A dry run exits 0 when it can print a plan, even if it reports a blocker.") {
				t.Errorf("help = %v, want the preview exit-code rule", help)
			}
			jsonArgs := append(append([]string{}, tc.args...), "--dry-run", "--output", "json")
			wantJSON := fmt.Sprintf(tc.json, tc.blocker+".") + "\n"
			const lookup = `For labels saved by a previous deletion, run "prompt-jail list --volume-references".`
			if tc.args[0] == "delete" {
				wantJSON = strings.TrimSuffix(wantJSON, "}\n") + fmt.Sprintf(",\"block_details\":[%q]}\n", lookup)
			}
			if got := promptJail(t, jsonArgs...); got != (invocation{stdout: wantJSON}) {
				t.Errorf("JSON dry run = %v, want %s", got, wantJSON)
			}
			textArgs := append(append([]string{}, tc.args...), "--dry-run")
			want := "Dry run: plan to " + tc.text + ".\nCannot run now: " + tc.blocker + ".\n"
			if tc.args[0] == "delete" {
				want += "  " + lookup + "\n"
			}
			if got := promptJail(t, textArgs...); got != (invocation{stdout: want}) {
				t.Errorf("text dry run = %v, want %s", got, want)
			}
		})
	}
	if got := promptJail(t, "list", "--output", "json"); got != (invocation{stdout: "{\"sandboxes\":[]}\n"}) {
		t.Errorf("list on an empty state store = %v", got)
	}
	if got := promptJail(t, "create", "demo", "--backend", "podman"); got.exitCode != 1 || got.stdout != "" || !strings.Contains(got.stderr, "adapter for backend \"podman\" is unavailable") {
		t.Errorf("create without an adapter = %v, want an unavailable adapter error", got)
	}
	if got := promptJail(t, "create", "demo"); got.exitCode != 2 || got.stdout != "" || !strings.Contains(got.stderr, "create requires --backend <backend>") {
		t.Errorf("create without --backend = %v, want a usage error naming the required option", got)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Errorf("the program touched the state directory: %v, %v", entries, err)
	}
}

func TestListReportsHealthyAndDamagedRecordsInTheShippedProgram(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_STATE_HOME", base)
	t.Setenv("LOCALAPPDATA", base)
	dir := filepath.Join(base, "prompt-jail", "sandboxes")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	healthy := filepath.Join(dir, "sandbox-demo.json")
	damaged := filepath.Join(dir, "sandbox-broken.json")
	if err := os.WriteFile(healthy, []byte(`{"schema_version":1,"name":"demo","id":"demo-id","backend":"podman"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(damaged, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}

	got := promptJail(t, "list", "--output", "json")
	var report struct {
		Sandboxes []struct {
			Name   string
			Reason string `json:"status_reason"`
		} `json:"sandboxes"`
		Problems []struct{ Path, Kind string } `json:"record_errors"`
	}
	if got.exitCode != 0 || got.stderr != "" || json.Unmarshal([]byte(got.stdout), &report) != nil ||
		len(report.Sandboxes) != 1 || report.Sandboxes[0].Name != "demo" || report.Sandboxes[0].Reason != "adapter_unavailable" ||
		len(report.Problems) != 1 || report.Problems[0].Path != damaged || report.Problems[0].Kind != "damaged" {
		t.Fatalf("partial listing = %v", got)
	}
	if preview := promptJail(t, "list", "--dry-run", "--output", "json"); preview != got {
		t.Errorf("list --dry-run = %v, want %v", preview, got)
	}
	if err := os.Remove(healthy); err != nil {
		t.Fatal(err)
	}
	failed := promptJail(t, "list", "--output", "json")
	if failed.exitCode != 1 || failed.stdout != "" || !strings.Contains(failed.stderr, "[no_readable_records]") ||
		!strings.Contains(failed.stderr, "Damaged record") || !strings.Contains(failed.stderr, damaged) ||
		failed != promptJail(t, "list") {
		t.Fatalf("all records damaged = %v", failed)
	}
}

func TestListLocalVolumeReferences(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_STATE_HOME", base)
	t.Setenv("LOCALAPPDATA", base)
	dir := filepath.Join(base, "prompt-jail", "sandboxes")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	run := func() invocation { return promptJail(t, "list", "--volume-references", "--output", "json") }
	if got := run(); got != (invocation{stdout: "{\"volume_references\":[]}\n"}) {
		t.Errorf("empty references: %v", got)
	}
	good := filepath.Join(dir, "volume-reference.demo.podman.original.json")
	bad := filepath.Join(dir, "volume-reference.demo.podman.other.json")
	for _, path := range []string{good, bad} {
		if err := os.WriteFile(path, []byte(`{"schema_version":1,"name":"demo","id":"original","backend":"podman"}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var report struct {
		References []struct{ Name, ID, Path string } `json:"volume_references"`
		Problems   []struct{ Kind, Path string }     `json:"record_errors"`
	}
	if got := run(); got.exitCode != 0 || got.stderr != "" || json.Unmarshal([]byte(got.stdout), &report) != nil ||
		len(report.References) != 1 || report.References[0].Path != good || report.References[0].ID != "original" ||
		len(report.Problems) != 1 || report.Problems[0].Kind != "damaged" || report.Problems[0].Path != bad {
		t.Fatalf("partial references: %v", got)
	}
	if got := promptJail(t, "list", "--volume-references", "--dry-run"); got.exitCode != 0 || !strings.Contains(got.stdout, "original") || !strings.Contains(got.stdout, "Skipped volume references") {
		t.Errorf("reference preview: %v", got)
	}
	if err := os.Remove(good); err != nil {
		t.Fatal(err)
	}
	if got := run(); got.exitCode != 1 || got.stdout != "" || !strings.Contains(got.stderr, "[no_readable_records]") || !strings.Contains(got.stderr, "Damaged volume reference") || !strings.Contains(got.stderr, bad) {
		t.Errorf("all references failed: %v", got)
	}
}
