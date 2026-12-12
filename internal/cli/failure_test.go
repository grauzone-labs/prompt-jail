package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
)

func requireFailure(t *testing.T, got execution, code string, status int) map[string]json.RawMessage {
	t.Helper()
	var doc map[string]json.RawMessage
	var problem struct {
		Code, Message string
		Details       []string
	}
	if got.exitCode != status || got.stderr != "" || json.Unmarshal([]byte(got.stdout), &doc) != nil ||
		json.Unmarshal(doc["error"], &problem) != nil || problem.Code != code || problem.Message == "" || problem.Details == nil {
		t.Fatalf("want one %s failure on stdout and exit %d, got %+v", code, status, got)
	}
	return doc
}

func TestLastOutputBeforeSeparatorFormatsEarlyErrors(t *testing.T) {
	for _, args := range [][]string{
		{"doctor", "--bogus", "--output", "json"},
		{"--output", "yaml", "doctor", "--output=json"},
		{"doctor", "--bogus", "--output=text", "--output=json", "--", "--output=text"},
	} {
		requireFailure(t, execute(args), "usage", 2)
	}
	for _, args := range [][]string{
		{"doctor", "--bogus", "--output", "yaml"},
		{"--output=json", "doctor", "--bogus", "--output", "text"},
		{"doctor", "--bogus", "--", "--output=json"},
	} {
		got := execute(args)
		if got.exitCode != 2 || got.stdout != "" || !strings.Contains(got.stderr, `unknown option "--bogus"`) {
			t.Errorf("%q: %+v", args, got)
		}
	}
}

func TestJSONFailures(t *testing.T) {
	dir := t.TempDir()
	invalid := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(invalid, []byte("["), 0600); err != nil {
		t.Fatal(err)
	}
	failed := filePrerequisite("Install", filepath.Join(dir, "absent"), func() error { return errors.New("failed") })
	var codes []string
	for _, tc := range []struct {
		code   string
		status int
		args   []string
		checks []backend.PrerequisiteCheck
		fields []string
	}{
		{"usage", 2, []string{"version", "oops"}, nil, nil},
		{"check_failed", 1, []string{"doctor"}, []backend.PrerequisiteCheck{{Name: "Broken"}}, []string{"shared", "backends"}},
		{"no_checks", 1, []string{"doctor"}, nil, nil},
		{"repair_failed", 1, []string{"setup", "--backend", "podman", "--yes"}, []backend.PrerequisiteCheck{failed}, []string{"plan", "backend", "checks", "shared", "restart_required"}},
		{"prerequisites_unmet", 1, []string{"setup", "--backend", "podman", "--yes"}, []backend.PrerequisiteCheck{checkResult("Manual", backend.PrerequisiteMissing, "Missing.", "Fix it.")}, []string{"plan", "backend", "checks", "shared", "restart_required"}},
		{"confirmation_required", 1, []string{"setup", "--backend", "podman"}, []backend.PrerequisiteCheck{failed}, nil},
		{"interrupted", 130, []string{"interrupt"}, nil, nil},
		{"cancelled", 1, []string{"decline"}, nil, nil},
		{"definition_invalid", 1, []string{"definition", "preview", invalid}, nil, nil},
		{"file_unreadable", 1, []string{"definition", "preview", filepath.Join(dir, "none")}, nil, nil},
		{"dry_run_unsupported", 1, []string{"change", "--dry-run"}, nil, nil},
		{"internal", 1, []string{"panic"}, nil, nil},
	} {
		codes = append(codes, tc.code)
		t.Run(tc.code, func(t *testing.T) {
			root := newRootCommandWithChecks(prerequisiteChecks{"podman": tc.checks}, func(io.Reader, io.Writer) error { t.Fatal("JSON setup tried to prompt"); return nil })
			// JSON setup never asks, so exercise its text refusal via a test command.
			decline := readOnly(&cobra.Command{Use: "decline", RunE: func(cmd *cobra.Command, args []string) error {
				return confirmationAnswer([]byte("no\n"), nil)
			}})
			change := &cobra.Command{Use: "change", Run: func(*cobra.Command, []string) { t.Fatal("changed in dry run") }}
			crash := readOnly(&cobra.Command{Use: "panic", Run: func(*cobra.Command, []string) { panic("fault") }})
			interrupt := readOnly(&cobra.Command{Use: "interrupt", RunE: func(*cobra.Command, []string) error { return &interruption{130} }})
			got := executeOn(root, append(tc.args, "--output=json"), decline, change, crash, interrupt)
			doc := requireFailure(t, got, tc.code, tc.status)
			if tc.code == "definition_invalid" && strings.Contains(string(doc["error"]), `reported):"`) {
				t.Errorf("unexpected colon before JSON details: %s", got.stdout)
			}
			if tc.code == "check_failed" && strings.Contains(got.stdout, "See the details") {
				t.Errorf("empty details reference: %s", got.stdout)
			}
			if strings.Contains(string(doc["error"]), " above") {
				t.Error("JSON refers to text above the message")
			}
			for _, key := range tc.fields {
				if doc[key] == nil {
					t.Errorf("missing %s in %s", key, got.stdout)
				}
			}
		})
	}
	help := execute([]string{"--help"})
	if !strings.Contains(help.stdout, `JSON mode never prompts, so it cannot return "cancelled".`) {
		t.Error("explain which failure a script cannot receive")
	}
	_, section, _ := strings.Cut(help.stdout, "Failure codes:\n")
	section, _, _ = strings.Cut(section, "\n\n")
	var listed []string
	for _, line := range strings.Split(section, "\n") {
		if len(line) > 80 {
			t.Errorf("error code meaning wraps at 80 columns: %s", line)
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			t.Fatalf("missing code or meaning in help: %q", line)
		}
		// The definition file is sandbox.yaml. Preview reads a component definition.
		if fields[0] == "file_unreadable" && strings.Join(fields[1:], " ") != "The definition could not be read." {
			t.Errorf("want the preview error to refer to a definition: %s", line)
		}
		if fields[0] == "no_checks" && !strings.Contains(line, "No checks are available") {
			t.Errorf("want the availability of checks explained: %s", line)
		}
		if fields[0] == "confirmation_required" && !strings.Contains(line, "cannot ask for confirmation") {
			t.Errorf("the failure to ask does not imply a plan exists: %s", line)
		}
		listed = append(listed, fields[0])
	}
	slices.Sort(listed)
	slices.Sort(codes)
	var defined []string
	for _, c := range errorCodes[codeUsage:] {
		if c.name == "" || c.meaning == "" {
			t.Fatal("missing error code or meaning in errorCodes")
		}
		defined = append(defined, c.name)
	}
	slices.Sort(defined)
	if !slices.Equal(defined, codes) || !slices.Equal(defined, listed) {
		t.Errorf("help lists %q and tests cover %q, want %q", listed, codes, defined)
	}
}

func TestHelpExplainsForcedExitStatus(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"setup", "--help"}} {
		help := strings.Join(strings.Fields(execute(args).stdout), " ")
		if !strings.Contains(help, "The first signal determines the exit code") {
			t.Errorf("%v does not explain which signal determines the exit code", args)
		}
	}
}

func TestJSONSetupRequiresExplicitApproval(t *testing.T) {
	checks := prerequisiteChecks{"podman": {{Name: "Example", Run: func(context.Context) (backend.PrerequisiteResult, error) {
		return backend.PrerequisiteResult{Status: backend.PrerequisiteMissing, Reason: "Missing.", Fix: "Install.", Repair: &backend.PrerequisiteRepair{Source: "Example", Apply: func(context.Context) error { t.Fatal("unapproved change"); return nil }}}, nil
	}}}}
	got := executeOn(newRootCommandWithChecks(checks, prepareSetupPrompt), []string{"setup", "--backend", "podman", "--output=json"})
	requireFailure(t, got, "confirmation_required", 1)
	if preview, approve := strings.Index(got.stdout, "--dry-run"), strings.Index(got.stdout, "--yes"); preview < 0 || approve <= preview {
		t.Errorf("want preview before approval in %s", got.stdout)
	}
}

func TestEveryCommandReportsJSONUsageErrors(t *testing.T) {
	var visit func(*cobra.Command, []string)
	visit = func(cmd *cobra.Command, path []string) {
		args := append(slices.Clone(path), "--bogus", "--output=json")
		t.Run(cmd.CommandPath(), func(t *testing.T) { requireFailure(t, execute(args), "usage", 2) })
		for _, child := range cmd.Commands() {
			if !child.Hidden {
				visit(child, append(path, child.Name()))
			}
		}
	}
	visit(newRootCommand(), nil)
}

func TestJSONDryRunIncludesPartialPlan(t *testing.T) {
	checks := prerequisiteChecks{"podman": {{Name: "Broken"}, checkResult("Manual", backend.PrerequisiteMissing, "Missing.", "Fix it.")}}
	got := executeOn(newRootCommandWithChecks(checks, prepareSetupPrompt), []string{"setup", "--backend", "podman", "--dry-run", "--output=json"})
	doc := requireFailure(t, got, "check_failed", 1)
	if !strings.Contains(string(doc["check_errors"]), "Broken") || !strings.Contains(string(doc["plan"]), "Manual") {
		t.Errorf("missing failure or partial plan: %s", got.stdout)
	}
}

func TestParsedOutputAndTestOptionsAfterDashValue(t *testing.T) {
	got := execute([]string{"setup", "--backend", "--output", "json"})
	if got.exitCode != 2 || got.stdout != "" || !strings.Contains(got.stderr, "unexpected argument") {
		t.Errorf("backend value mistaken for output flag: %+v", got)
	}
	got = execute([]string{"doctor", "--backend", "--", "--output=json"})
	requireFailure(t, got, "usage", 2)

	got = execute([]string{"doctor", "--backend", "--", "--help", "-test.v"})
	if got.exitCode != 2 || !strings.Contains(got.stderr, `unknown option "-test.v"`) {
		t.Errorf("test option after backend value: %+v", got)
	}

	got = execute([]string{"doctor", "--backend", "--", "--", "-test.v"})
	if got.exitCode != 2 || !strings.Contains(got.stderr, `unexpected argument "-test.v"`) {
		t.Errorf("argument after separator: %+v", got)
	}
}

func TestWrappedFailureKeepsReport(t *testing.T) {
	for _, format := range []string{"text", "json"} {
		command := readOnly(&cobra.Command{Use: "inspect", RunE: func(*cobra.Command, []string) error {
			var err error = &failedReport{error: errors.New("failed"), report: outsideText{Value: "observation"}}
			return fmt.Errorf("inspection: %w", err)
		}})
		got := execute([]string{"inspect", "--output", format}, command)
		if format == "text" {
			if got.exitCode != 1 || got.stdout != "" || !strings.Contains(got.stderr, "observation\n\nprompt-jail: inspection: failed") {
				t.Errorf("text failure lost its report: %+v", got)
			}
		} else {
			doc := requireFailure(t, got, "internal", 1)
			if string(doc["value"]) != `"observation"` {
				t.Errorf("JSON failure lost its report: %+v", got)
			}
		}
	}
}

func TestJSONPanicGivesReportingGuidanceWithoutLeakingValues(t *testing.T) {
	crash := readOnly(&cobra.Command{Use: "crash", Run: func(*cobra.Command, []string) { panic("private data") }})
	got := execute([]string{"crash", "--output=json"}, crash)
	requireFailure(t, got, "internal", 1)
	if strings.Contains(got.stdout, "private data") || !strings.Contains(got.stdout, "prompt-jail version") {
		t.Errorf("want safe reproduction guidance: %s", got.stdout)
	}
}

func TestJSONFailureKeepsReadableCharacters(t *testing.T) {
	command := readOnly(&cobra.Command{Use: "inspect", RunE: func(*cobra.Command, []string) error {
		return &failedReport{error: errors.New("cannot read a&b.yaml"), report: outsideText{Value: "<a&b>"}}
	}})
	got := execute([]string{"inspect", "--output=json"}, command)
	requireFailure(t, got, "internal", 1)
	if !strings.Contains(got.stdout, "a&b.yaml") || !strings.Contains(got.stdout, "<a&b>") {
		t.Errorf("unexpected HTML escaping in JSON: %s", got.stdout)
	}
}

// A report can't supply its own top-level error, even a null one.
func TestJSONFailureRejectsReservedReportField(t *testing.T) {
	type conflictingReport struct {
		outsideText
		Problem any `json:"error"`
	}
	for _, tc := range []struct {
		cause  error
		code   string
		status int
	}{
		{errInspectionFailed, "check_failed", 1},
		{&interruption{130}, "interrupted", 130},
		{&interruption{143}, "interrupted", 143},
	} {
		command := readOnly(&cobra.Command{Use: "inspect", RunE: func(*cobra.Command, []string) error {
			return &failedReport{error: tc.cause, report: conflictingReport{}}
		}})
		got := execute([]string{"inspect", "--output=json"}, command)
		doc := requireFailure(t, got, tc.code, tc.status)
		var problem diagnostic
		if err := json.Unmarshal(doc["error"], &problem); err != nil {
			t.Fatal(err)
		}
		if len(doc) != 1 || problem.Message != tc.cause.Error() || len(problem.Details) != 1 ||
			!strings.Contains(problem.Details[0], "reserved") || strings.Contains(problem.Details[0], "internal error") {
			t.Errorf("want the original error with a reserved field diagnostic: %s", got.stdout)
		}
	}
}

func TestJSONResultsReserveErrorForFailures(t *testing.T) {
	type futureResult struct {
		outsideText
		Problem string `json:"error,omitempty"`
	}
	cmd := readOnly(&cobra.Command{Use: "sample", RunE: func(cmd *cobra.Command, args []string) error {
		options := globalOptions{output: formatJSON}
		return options.print(cmd.OutOrStdout(), futureResult{Problem: "conflict"})
	}})
	got := execute([]string{"sample", "--output=json"}, cmd)
	doc := requireFailure(t, got, "internal", 1)
	if len(doc) != 1 || !strings.Contains(got.stdout, "reserved") || strings.Contains(got.stdout, "conflict") {
		t.Errorf("want only a diagnostic about the reserved field: %s", got.stdout)
	}
}

func TestJSONSetupExplainsWhenNoPlanCanBePreviewed(t *testing.T) {
	root := newRootCommandWithChecks(nil, prepareSetupPrompt)
	got := executeOn(root, []string{"setup", "--backend", "podman", "--output=json"})
	doc := requireFailure(t, got, "confirmation_required", 1)
	var problem diagnostic
	if err := json.Unmarshal(doc["error"], &problem); err != nil {
		t.Fatal(err)
	}
	if problem.Message != "setup cannot ask for confirmation in JSON mode" ||
		len(problem.Details) != 2 || !strings.Contains(problem.Details[0], "no prerequisite checks for podman") ||
		!strings.Contains(problem.Details[0], "--dry-run and --yes would both return no_checks") ||
		!strings.Contains(problem.Details[1], "prompt-jail setup --help") {
		t.Errorf("want the approval rule, why retrying would fail and the help command: %s", got.stdout)
	}
}

func TestNoChecksKeepsTheSameDiagnosticInBothFormats(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		message string
	}{
		{[]string{"doctor"}, "this version has no prerequisite checks"},
		{[]string{"setup", "--backend", "wslc", "--yes"}, "this version has no prerequisite checks for wslc"},
	} {
		got := executeOn(newRootCommandWithChecks(nil, prepareSetupPrompt), tc.args)
		if got.exitCode != 1 || got.stderr != "prompt-jail: "+tc.message+"\n" || got.stdout != "" {
			t.Errorf("unexpected text diagnostic: %+v", got)
		}
		got = executeOn(newRootCommandWithChecks(nil, prepareSetupPrompt), append(tc.args, "--output=json"))
		doc := requireFailure(t, got, "no_checks", 1)
		var problem diagnostic
		if err := json.Unmarshal(doc["error"], &problem); err != nil || problem.Message != tc.message ||
			problem.Details == nil || len(problem.Details) != 0 {
			t.Errorf("want the same message and an empty details array: %s", got.stdout)
		}
	}
}

func TestInterruptReportCannotBeReplaced(t *testing.T) {
	var state interruptState
	first := newSetupRun("podman")
	if err := state.trackChanges(first); err != nil {
		t.Fatal(err)
	}
	err := state.trackChanges(newSetupRun("wslc"))
	if err == nil || !state.reports(first) {
		t.Fatal("a second registration must fail and preserve the original report")
	}
}

func TestInterruptedSetupOmitsPreviewAdviceForDryRunsAndMissingChecks(t *testing.T) {
	for _, tc := range []struct {
		option string
		checks prerequisiteChecks
	}{
		{"--yes", nil},
		{"--dry-run", prerequisiteChecks{"podman": {checkResult("Tool", backend.PrerequisiteOK, "Present.", "")}}},
	} {
		root := newRootCommandWithChecks(tc.checks, prepareSetupPrompt)
		state := new(interruptState)
		ctx, stop := context.WithCancelCause(context.WithValue(context.Background(), interruptStateKey{}, state))
		args := []string{"setup", "--backend", "podman", tc.option}
		root.SetContext(withTypedWords(ctx, args))
		root.SetArgs(args)
		stop(&interruption{130})
		err := executeCommand(root, nil, state)
		if failure := classifyFailure(err); failure.code != codeInterrupted || failure.status != 130 || strings.Contains(err.Error(), "--dry-run") {
			t.Errorf("%s: want an interrupt without a preview suggestion, got %v (exit %d)", tc.option, err, failure.status)
		}
		var stdout bytes.Buffer
		status := publishJSONFailure(&stdout, err)
		doc := requireFailure(t, execution{stdout: stdout.String(), exitCode: status}, "interrupted", 130)
		if len(doc) != 1 {
			t.Errorf("%s: unexpected report before applying fixes: %s", tc.option, &stdout)
		}
	}
}

func TestJSONPreservesPunctuationInDetailedMessages(t *testing.T) {
	err := &detailedError{summary: "invalid path C:", details: []string{"drive unavailable"}}
	if got, _ := describeFailure(formatJSON, err); got.Message != err.Error() {
		t.Errorf("got %q, want %q", got.Message, err.Error())
	}
}

func TestSetupRequiresInterruptTrackingOnlyWhenApplying(t *testing.T) {
	checks := prerequisiteChecks{"podman": {filePrerequisite("Install", filepath.Join(t.TempDir(), "absent"), func() error {
		t.Fatal("repair ran without an interrupt report")
		return nil
	})}}
	executeDirectly := func(option string) error {
		root := newRootCommandWithChecks(checks, prepareSetupPrompt)
		args := []string{"setup", "--backend", "podman", option, "--output=json"}
		root.SetContext(withTypedWords(context.Background(), args))
		root.SetArgs(args)
		root.SetOut(io.Discard)
		root.SetErr(io.Discard)
		return root.Execute()
	}
	if err := executeDirectly("--dry-run"); err != nil {
		t.Errorf("a read-only preview needs no interrupt report: %v", err)
	}
	if err := executeDirectly("--yes"); err == nil || !strings.Contains(err.Error(), "interrupt") {
		t.Errorf("want an explicit failure when applying outside run, got %v", err)
	}
}

func TestSetupDoesNotPromptAfterAnInterrupt(t *testing.T) {
	ctx, stop := context.WithCancelCause(t.Context())
	signal := &interruption{130}
	stop(signal)
	err := confirmSetup(ctx, strings.NewReader("yes\n"), io.Discard, func(io.Reader, io.Writer) error {
		t.Fatal("attempted to discard input after an interrupt")
		return nil
	})
	if !errors.Is(err, signal) {
		t.Errorf("want the signal that stopped setup, got %v", err)
	}
}

func TestOnlyPrerequisiteReportsReferToTheirDetails(t *testing.T) {
	for _, tc := range []struct {
		report result
		cause  error
		want   string
	}{
		{doctorResult{}, errInspectionFailed, ". See the details above"},
		{setupPreview{}, errInspectionFailed, ". See the details above"},
		{setupResult{}, errInspectionFailed, ". See the details above"},
		{setupResult{}, errPrerequisitesUnmet, ". See the report above for fixes"},
		{outsideText{}, errInspectionFailed, ""},
	} {
		err := &failedReport{error: tc.cause, report: tc.report}
		text, _ := describeFailure(formatText, err)
		doc, _ := describeFailure(formatJSON, err)
		if text.Message != tc.cause.Error()+tc.want || doc.Message != tc.cause.Error() {
			t.Errorf("%T: text %q, JSON %q", tc.report, text.Message, doc.Message)
		}
	}
}

func TestRedirectedInterruptStartsWithDiagnostic(t *testing.T) {
	var redirected bytes.Buffer
	publishResult(io.Discard, &redirected, &bytes.Buffer{}, false, &interruption{130})
	if got := redirected.String(); got != "prompt-jail: interrupted\n" {
		t.Errorf("redirected: %q", got)
	}
}

func TestInterruptedSetupDoesNotInheritInspectionGuidance(t *testing.T) {
	var report result = interruptedSetupReport{}
	if _, ok := report.(reportWithGuidance); ok {
		t.Error("an interrupt has no final inspection to refer to")
	}
}

func TestRootHelpPutsCommandsBeforeTheReference(t *testing.T) {
	help := execute([]string{"--help"})
	_, after, found := strings.Cut(help.stdout, "Commands:\n")
	for _, section := range []string{"Failure codes:", "A second signal", "Exit codes:"} {
		if !found || !strings.Contains(after, section) {
			t.Errorf("want %q after the command list", section)
		}
	}
	for _, name := range []string{"doctor", "setup", "version", "backend"} {
		if strings.Contains(execute([]string{name, "--help"}).stdout, "Failure codes:") {
			t.Errorf("%s inherited the root reference", name)
		}
	}
}

func TestEarlyScanHasNoShortOptionsThatConsumeValues(t *testing.T) {
	var visit func(*cobra.Command)
	visit = func(cmd *cobra.Command) {
		cmd.LocalFlags().VisitAll(func(flag *pflag.Flag) {
			if flag.Shorthand != "" && flag.NoOptDefVal == "" {
				t.Errorf("%s: teach takesSeparateValue about -%s before adding a short option that can consume --", cmd.CommandPath(), flag.Shorthand)
			}
		})
		for _, child := range cmd.Commands() {
			visit(child)
		}
	}
	visit(newRootCommand())
}

func TestOnlyOutermostDiagnosticSuppliesDetails(t *testing.T) {
	inner := &detailedError{code: codeNoChecks, summary: noChecksMessage, details: []string{"inner detail"}}
	err := fmt.Errorf("setup: %w", &detailedError{
		summary: "inspection failed",
		details: []string{"see the setup plan"},
		cause:   inner,
	})
	problem, status := describeFailure(formatJSON, err)
	if status != 1 || problem.Code != "no_checks" || problem.Message != err.Error() ||
		!slices.Equal(problem.Details, []string{"see the setup plan"}) {
		t.Errorf("want the wrapped code with only the outer diagnostic, got %+v (exit %d)", problem, status)
	}
}

func TestOuterDetailsReplaceInnerUsageHint(t *testing.T) {
	err := &detailedError{
		summary: "invalid input",
		details: []string{"see the report"},
		cause:   newUsageError(newRootCommand(), "missing argument"),
	}
	problem, status := describeFailure(formatText, err)
	if status != 2 || problem.usage != "" || !slices.Equal(problem.Details, err.details) {
		t.Errorf("want only the outer details with the usage exit status, got %+v (%d)", problem, status)
	}
}

func TestFailurePreservesReportFields(t *testing.T) {
	type emptyReport struct {
		outsideText `json:"-"`
	}
	type nestedReport struct {
		outsideText
		Number uint64         `json:"number"`
		Nested map[string]int `json:"nested"`
	}
	for _, report := range []result{
		doctorResult{}, setupResult{}, emptyReport{},
		nestedReport{outsideText{Value: "raw }<&>\n\x1b"}, 9007199254740993, map[string]int{"error": 2}},
	} {
		var success, failure bytes.Buffer
		opts := globalOptions{output: formatJSON}
		if err := opts.print(&success, report); err != nil {
			t.Fatal(err)
		}
		status := publishJSONFailure(&failure, &failedReport{error: errInspectionFailed, report: report})
		got := requireFailure(t, execution{stdout: failure.String(), exitCode: status}, "check_failed", 1)
		want := `{"error":` + string(got["error"])
		if fields := strings.TrimSuffix(strings.TrimPrefix(success.String(), "{"), "}\n"); fields != "" {
			want += "," + fields
		}
		if failure.String() != want+"}\n" {
			t.Errorf("%T: want diagnostic followed by original fields %s, got %s", report, &success, &failure)
		}
	}
}

func TestJSONDetailsMatchRecordedDetailLines(t *testing.T) {
	for _, err := range []error{newNoChecksError("podman"), noPlanToApprove("podman")} {
		var detail *detailedError
		if !errors.As(err, &detail) {
			t.Fatalf("expected a detailed failure for %v", err)
		}
		doc, _ := describeFailure(formatJSON, err)
		if doc.Details == nil || !slices.Equal(doc.Details, detail.details) {
			t.Errorf("%s: got %q, want exactly %q", doc.Code, doc.Details, detail.details)
		}
	}
}

func TestReportGuidanceKeepsExistingPunctuation(t *testing.T) {
	for _, summary := range []string{"check failed", "check failed.", "check failed!"} {
		cause := withCode(codeCheckFailed, errors.New(summary))
		err := &failedReport{error: cause, report: doctorResult{}}
		text, _ := describeFailure(formatText, err)
		want := "check failed. See the details above"
		if strings.HasSuffix(summary, "!") {
			want = "check failed! See the details above"
		}
		if text.Message != want {
			t.Errorf("got %q, want %q", text.Message, want)
		}
	}
}

func TestJSONResultReservesOnlyTheExactTopLevelErrorKey(t *testing.T) {
	type resultWithSimilarNames struct {
		outsideText
		Other  string            `json:"Error"`
		Nested map[string]string `json:"nested"`
	}
	encoded, err := encodeResult(resultWithSimilarNames{Other: "OK", Nested: map[string]string{"error": "inside"}})
	if err != nil || !bytes.Contains(encoded, []byte(`"Error":"OK"`)) || !bytes.Contains(encoded, []byte(`"nested":{"error":"inside"}`)) {
		t.Errorf("unrelated field disappeared: %s (%v)", encoded, err)
	}
}

// A value that looks like an option can fool the raw scan. Both an
// argument error before the pre-run hook and a panic during the action
// must use the format that Cobra actually parsed.
func TestParsedFormatWinsBeforeAndDuringExecution(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		extra      []string
		status     int
	}{
		{"argument error", "usage", []string{"extra"}, 2},
		{"panic", "internal", nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := newRootCommand()
			root.PersistentFlags().String("label", "", "label")
			cmd := readOnly(&cobra.Command{Use: "sample", Args: noArguments, Run: func(*cobra.Command, []string) {
				panic("private data")
			}})
			args := append([]string{"sample", "--output=json", "--label", "--output=text"}, tc.extra...)
			got := executeOn(root, args, cmd)
			requireFailure(t, got, tc.code, tc.status)
			if strings.Contains(got.stdout, "private data") {
				t.Fatal("JSON panic exposed its payload")
			}
		})
	}
}

func TestGoTestOptionRefusalDoesNotDependOnSeparator(t *testing.T) {
	for _, suffix := range [][]string{nil, {"--", "-test.after"}} {
		args := append([]string{"doctor", "--backend", "-test.value", "--output=json"}, suffix...)
		got := execute(args)
		requireFailure(t, got, "usage", 2)
		if !strings.Contains(got.stdout, "unknown option") || !strings.Contains(got.stdout, "-test.value") {
			t.Errorf("%q: expected refusal of the first test option, got %s", args, got.stdout)
		}
	}
}
