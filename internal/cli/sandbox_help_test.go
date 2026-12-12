package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/grauzone-labs/prompt-jail/internal/sandbox"
)

func TestMainWithNilArgumentsShowsHelpWithoutReadingProcessArguments(t *testing.T) {
	original := os.Args
	t.Cleanup(func() { os.Args = original })
	os.Args = []string{original[0], "version"}
	var stdout, stderr bytes.Buffer
	if code := Main(nil, &stdout, &stderr); code != 0 || stderr.Len() != 0 || !strings.Contains(stdout.String(), "Usage:") {
		t.Fatalf("Main(nil) = %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
}

func TestHelpExplainsTheListFailureReport(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"list", "--help"}} {
		got := executeOn(newRootCommand(), args)
		help := strings.Join(strings.Fields(got.stdout), " ")
		if got.exitCode != 0 || got.stderr != "" || !strings.Contains(help, "plain text on stderr") {
			t.Errorf("%v should explain where to read the report when every record fails", args)
		}
	}
}

func TestListHelpShowsTheResolvedStateDirectoryWithoutOpeningIt(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_STATE_HOME", base)
	t.Setenv("LOCALAPPDATA", base)
	dir := filepath.Join(base, "prompt-jail", "sandboxes")
	for _, args := range [][]string{{"list", "--help"}, {"help", "list"}} {
		got := execute(args)
		if got.exitCode != 0 || !strings.Contains(got.stdout, dir) || got.stderr != "" || strings.Index(got.stdout, dir) > strings.Index(got.stdout, "Status and identity checks") {
			t.Errorf("%v missing resolved state directory: %+v", args, got)
		}
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("help created the directory: %v", err)
	}
	got := sandboxCLI(t, "private\npath\x1b[2J", nil, "", "list", "--help")
	if !strings.Contains(got.stdout, `private\npath`) || strings.Contains(got.stdout, "\x1b") {
		t.Errorf("unescaped state directory: %q", got.stdout)
	}
}

func TestListHelpWrapsIdentitySteps(t *testing.T) {
	got := executeOn(newRootCommand(), []string{"list", "--help"})
	intro, reference, ok := strings.Cut(got.stdout, "Usage:")
	examples, _, _ := strings.Cut(reference, "Options:")
	if !strings.Contains(intro, `"unknown"`) || !strings.Contains(intro, "adapter is unavailable") || !strings.Contains(intro, "could not verify") {
		t.Error("explain unknown status before the examples")
	}
	if !strings.Contains(intro, "advice after the rows") || !strings.Contains(intro, "prompt-jail list") {
		t.Error("tell readers where to find recovery steps before the code reference")
	}
	if !strings.Contains(intro, "skipped records or volume references") || !strings.Contains(intro, `"record_errors"`) || !strings.Contains(intro, "exit 0") {
		t.Error("explain that both listings may have record_errors on exit 0")
	}
	if !strings.Contains(intro, "every record or every requested volume reference") || !strings.Contains(intro, "list exits 1") {
		t.Error("explain when skipped files cause the entire listing to fail")
	}
	if !ok || strings.Count(intro+examples, "\n") > 18 || !strings.Contains(reference, "Status and identity checks") {
		t.Error("show usage and examples before the detailed reference")
	}
	before, after, found := strings.Cut(got.stdout, "State directory for this command\n")
	_, referenceText, _ := strings.Cut(after, "\n")
	if !found || !strings.Contains(referenceText, "Status and identity checks") {
		t.Error("show the state directory before the code tables")
	}
	beforeCodes, _, _ := strings.Cut(referenceText, "JSON reference")
	if !strings.Contains(beforeCodes, "ls -ld") || !strings.Contains(beforeCodes, "one hard link") {
		t.Error("explain how to check a local file before the code reference")
	}
	if !strings.Contains(referenceText, "If a listing fails") || !strings.Contains(referenceText, "partial results on stderr") {
		t.Error("explain where to find partial results on cancellation")
	}
	for _, heading := range []string{"Status and identity checks", "If a listing fails", "JSON reference"} {
		_, after, found = strings.Cut(after, heading)
		if !found {
			t.Fatalf("want %q after the state directory and previous sections", heading)
		}
	}
	help := before + referenceText
	checkHelpWidth(t, "list", help)
	help = strings.Join(strings.Fields(help), " ")
	for _, phrase := range []string{
		"backend administrator for the label keys", "verify a path, ask your local system administrator",
		"does not follow symbolic links",
		"sandbox-<name>.json", ".backup", "An adapter connects prompt-jail to the backend", "Labels", "1. Do not delete", "trusted backup", "plain text on stderr", "volume reference",
		"[no_readable_records] All records or all volume references failed",
	} {
		if !strings.Contains(help, phrase) {
			t.Errorf("missing help: %s", phrase)
		}
	}
}

func TestLifecycleHelpExplainsRelativeStatePaths(t *testing.T) {
	for _, command := range []string{"list", "start", "stop", "delete", "create"} {
		got := executeOn(newRootCommand(), []string{command, "--help"})
		if command != "list" {
			if !strings.Contains(got.stdout, "prompt-jail list --help") {
				t.Errorf("%s help must point to the state path rules", command)
			}
			continue
		}
		help := strings.Join(strings.Fields(got.stdout), " ")
		for _, path := range []string{
			"$XDG_STATE_HOME/prompt-jail/sandboxes", "~/.local/state",
			`%LOCALAPPDATA%\prompt-jail\sandboxes`, `AppData\Local under your home folder`,
			"relative paths use the default",
		} {
			if !strings.Contains(help, path) {
				t.Errorf("missing state path guidance: %s", path)
			}
		}
	}
}

func TestLifecycleHelpDescribesStatusLimits(t *testing.T) {
	for command, want := range map[string]string{
		"list":  "5 seconds each and 15 seconds in total",
		"start": "Each status check has up to 5 seconds within the change limit.",
		"stop":  "This check has up to 5 seconds within the change limit.",
	} {
		got := execute([]string{command, "--help"})
		help := strings.Join(strings.Fields(got.stdout), " ")
		if got.exitCode != 0 || !strings.Contains(help, want) {
			t.Errorf("%s help should contain %q", command, want)
		}
		if command == "stop" && (!strings.Contains(help, "final check has its own 5 seconds") || !strings.Contains(help, "even on failure")) {
			t.Error("stop help omits the independent final check")
		}
	}
}

func checkHelpWidth(t *testing.T, command, help string) {
	t.Helper()
	for line := range strings.SplitSeq(help, "\n") {
		if utf8.RuneCountInString(line) > 80 {
			t.Errorf("%s help exceeds 80 columns: %s", command, line)
		}
	}
}

func TestLifecycleHelpExplainsLimitsOnChanges(t *testing.T) {
	for _, command := range []string{"create", "start", "stop", "delete"} {
		got := executeOn(newRootCommand(), []string{command, "--help"})
		checkHelpWidth(t, command, got.stdout)
		help := strings.Join(strings.Fields(got.stdout), " ")
		if !strings.Contains(help, "With an adapter, a lock timeout (10 seconds)") || !strings.Contains(help, "no backend change") {
			t.Errorf("%s help omits the lock wait or its outcome", command)
		}
		if !strings.Contains(help, "change times out (10 minutes)") || !strings.Contains(help, `run "prompt-jail list" before retrying`) {
			t.Errorf("%s help omits the change limit or how to check the outcome", command)
		}
		if (command == "create" || command == "start") && !strings.Contains(help, "30 seconds for cleanup") {
			t.Errorf("%s help omits the cleanup limit", command)
		}
	}
}

func TestDeleteHelpNamesPreconditionsForConfirmation(t *testing.T) {
	got := execute([]string{"delete", "--help"})
	help := strings.Join(strings.Fields(got.stdout), " ")
	if got.exitCode != 0 || !strings.Contains(help, "Before prompting, delete checks for a usable adapter and a free lock.") ||
		!strings.Contains(help, "When keeping volumes, it also checks for a conflicting volume reference.") ||
		!strings.Contains(help, "Only after confirmation does delete wait up to 10 seconds for the lock.") {
		t.Errorf("missing checks before confirmation: %s", got.stdout)
	}
}

func TestListingAndDeletionHelpKeepUsageNearTheTop(t *testing.T) {
	for _, name := range []string{"list", "delete"} {
		got := executeOn(newRootCommand(), []string{name, "--help"})
		before, _, ok := strings.Cut(got.stdout, "Usage:")
		if !ok || strings.Count(before, "\n") > 30 {
			t.Errorf("%s help has %d lines before usage", name, strings.Count(before, "\n"))
		}
	}
}

func TestStartHelpNamesPostStartVerification(t *testing.T) {
	got := execute([]string{"start", "--help"})
	help := strings.Join(strings.Fields(got.stdout), " ")
	if !strings.Contains(help, "identity check after startup fails") || !strings.Contains(help, "rechecks the identity") {
		t.Errorf("start help omits cleanup on failed identity verification: %s", help)
	}
}

func TestChangeHelpOpensWithTheActionAndAdapterRequirement(t *testing.T) {
	for _, action := range []string{"create", "start", "stop", "delete"} {
		got := execute([]string{action, "--help"})
		opening, _, _ := strings.Cut(got.stdout, "\n\n")
		if got.exitCode != 0 || !strings.HasPrefix(strings.ToLower(opening), action+" ") || !strings.Contains(opening, "Without an adapter for the backend, only a dry run is available.") {
			t.Errorf("%s help should introduce the action and adapter requirement: %q", action, opening)
		}
	}
}

func TestLifecycleHelpIdentifiesContainersAndLabelChecks(t *testing.T) {
	for action, want := range map[string]string{
		"list":   "an agent container and a gateway container",
		"delete": "until an adapter verifies both labels",
	} {
		got := execute([]string{action, "--help"})
		if got.exitCode != 0 || !strings.Contains(strings.Join(strings.Fields(got.stdout), " "), want) {
			t.Errorf("%s help lacks %q", action, want)
		}
	}
}

func TestListFlagDescribesTheSavedLabelValues(t *testing.T) {
	help := execute([]string{"list", "--help"})
	for _, line := range strings.Split(help.stdout, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "--volume-references ") && strings.Contains(line, "label values") {
			return
		}
	}
	t.Error("list --volume-references help should identify the saved label values")
}

func TestLifecycleHelpForInstalledBinary(t *testing.T) {
	for action, want := range map[string]string{
		"list":   "A volume reference saves",
		"delete": "Delete the sandbox on its backend and free its name",
	} {
		got := execute([]string{action, "--help"})
		if got.exitCode != 0 || !strings.Contains(got.stdout, want) {
			t.Errorf("%s help lacks %q", action, want)
		}
	}
}

func TestListHelpExplainsStatusCodesOffline(t *testing.T) {
	got := execute([]string{"list", "--help"})
	for _, phrase := range []string{
		"JSON reference", "file type, owner, permissions and hard links", "Do not edit the schema version",
		sandbox.BusyIdentifierWarning,
		"adapter_problem", "adapter_message", `"status_detail" can be "busy" or "lock_error" for either "status_reason" value`, `"status_message" is optional`,
	} {
		if !strings.Contains(got.stdout, phrase) {
			t.Errorf("missing JSON help: %s", phrase)
		}
	}
	if got.exitCode != 0 || !strings.Contains(got.stdout, "label key") || !strings.Contains(got.stdout, "Even with --output json") {
		t.Fatalf("want label and JSON failure guidance, got %+v", got)
	}
	for _, group := range []struct {
		title string
		codes []string
	}{
		{"Adapter problems (adapter_problem)", sandbox.KnownAdapterProblems()},
		{"Status checks (status_detail)", sandbox.KnownStatusDetails()},
		{"Preview blockers (block_codes)", sandbox.KnownPreviewBlockers()},
		{"Record errors (record_errors[].kind or block_codes)", sandbox.KnownRecordKinds()},
	} {
		_, section, ok := strings.Cut(got.stdout, group.title+"\n")
		if !ok {
			t.Errorf("missing help for %s", group.title)
			continue
		}
		section, _, _ = strings.Cut(section, "\n\n")
		var codes []string
		column := 0
		for line := range strings.SplitSeq(strings.TrimRight(section, "\n"), "\n") {
			keys, explanation, ok := strings.Cut(strings.TrimSpace(line), "  ")
			explanation = strings.TrimSpace(explanation)
			if !ok || !startsWithCapital(explanation) || !strings.HasSuffix(explanation, ".") {
				t.Errorf("missing explanation in %s: %q", group.title, line)
			}
			if keys == sandbox.DetailBusy {
				wait := strings.Index(strings.ToLower(explanation), "wait")
				retry := strings.Index(explanation, `"prompt-jail list"`)
				if wait < 0 || retry < wait {
					t.Errorf("busy should tell users to wait before retrying the listing: %q", line)
				}
			}
			start := len(line) - len(explanation)
			if column == 0 {
				column = start
			} else if start != column {
				t.Errorf("misaligned explanation for %s in %s", keys, group.title)
			}
			codes = append(codes, strings.Split(keys, ", ")...)
		}
		slices.Sort(codes)
		slices.Sort(group.codes)
		if !slices.Equal(codes, group.codes) {
			t.Errorf("%s lists %v, want %v", group.title, codes, group.codes)
		}
	}
	if strings.Contains(got.stdout, "blob/main") {
		t.Error("installed help depends on a different revision")
	}
}

func startsWithCapital(message string) bool {
	first, _ := utf8.DecodeRuneInString(message)
	return unicode.IsUpper(first)
}
