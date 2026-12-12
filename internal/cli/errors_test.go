package cli

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// Through the program, every text from outside reaches an error message
// already quoted, so the end-to-end tests cannot show that printError itself
// escapes what a later error may forget to quote. \x1b starts an escape
// sequence that a terminal obeys.
func TestErrorMessageIsPrintedOnOneHarmlessLine(t *testing.T) {
	var stderr bytes.Buffer

	printError(&stderr, errors.New("host \x1b[2Jevil\nprompt-jail: done"))

	want := `prompt-jail: host \x1b[2Jevil\nprompt-jail: done` + "\n"
	if stderr.String() != want {
		t.Errorf("stderr = %q, want %q", stderr.String(), want)
	}
}

// A detail is text of its own line. Through the program, the details of the
// one error that has them reach printError already quoted, so the end-to-end
// tests cannot show that printError escapes them itself.
func TestEveryDetailOfAnErrorIsPrintedOnOneHarmlessLine(t *testing.T) {
	var stderr bytes.Buffer

	printError(&stderr, &detailedError{
		summary: "the file has 2 problems:",
		details: []string{"line 1: bad \x1b[2Jvalue", "line 2: bad\nprompt-jail: done"},
	})

	want := "prompt-jail: the file has 2 problems:\n" +
		`  line 1: bad \x1b[2Jvalue` + "\n" +
		`  line 2: bad\nprompt-jail: done` + "\n"
	if stderr.String() != want {
		t.Errorf("stderr = %q, want %q", stderr.String(), want)
	}
}

// No command of the program has a number option yet. Go's own message for
// a wrong number is "strconv.ParseInt: parsing ...: invalid syntax".
func TestWrongValueForANumberOptionSaysWhatToUseInstead(t *testing.T) {
	for _, tc := range []struct {
		option string
		want   string
	}{
		{"--times=many", `invalid value "many" for option --times: use a whole number`},
		{"--copies=-1", `invalid value "-1" for option --copies: use a whole number that is not negative`},
		{"--share=half", `invalid value "half" for option --share: use a number`},
	} {
		t.Run(tc.option, func(t *testing.T) {
			var ran, dryRun bool
			command := readOnly(recordingCommand(&ran, &dryRun))
			command.Flags().Int("times", 1, "")
			command.Flags().Uint("copies", 1, "")
			command.Flags().Float64("share", 1, "")

			got := execute([]string{"act", tc.option}, command)

			want := execution{
				stderr:   "prompt-jail: " + tc.want + "\n" + `Run "prompt-jail act --help" for usage.` + "\n",
				exitCode: 2,
			}
			if ran || got != want {
				t.Errorf("act %s: ran = %v, %+v; want %+v", tc.option, ran, got, want)
			}
		})
	}
}

// Go itself ends a program that panics with exit code 2, which prompt-jail
// uses for a command line that was not understood.
func TestPanicOfACommandIsAFailureNotAWrongCommandLine(t *testing.T) {
	panicking := readOnly(&cobra.Command{
		Use:  "act [options]",
		Args: noArguments,
		RunE: func(cmd *cobra.Command, args []string) error { panic("no such \x1b[2Jthing") },
	})

	got := execute([]string{"act"}, panicking)

	firstLines := `prompt-jail: internal error: no such \x1b[2Jthing` + "\n" +
		"This is a bug in prompt-jail. Please report it at https://github.com/grauzone-labs/prompt-jail/issues with the lines below.\n"
	if got.exitCode != 1 || got.stdout != "" || !strings.HasPrefix(got.stderr, firstLines) {
		t.Errorf("%+v; want exit code 1, no stdout and stderr that starts with %q", got, firstLines)
	}
}

func TestClassifyingAnErrorPreservesItsDetails(t *testing.T) {
	for code := codeUsage; code < errorCodeCount; code++ {
		var stderr bytes.Buffer
		err := withCode(code, &detailedError{summary: "failed", details: []string{"first", "second"}})
		printError(&stderr, err)
		want := "prompt-jail: failed"
		if stderr.String() != want+"\n  first\n  second\n" {
			t.Errorf("%s changed the diagnostic: %q", errorCodes[code].name, stderr.String())
		}
	}
}

func TestExplicitInternalCodeOverridesWrappedFailure(t *testing.T) {
	err := withCode(codeInternal, errNoPrerequisiteChecks)
	if failure := classifyFailure(err); failure.code != codeInternal || failure.status != 1 {
		t.Errorf("explicit internal code lost, got %s, status %d", errorCodes[failure.code].name, failure.status)
	}
}

func TestFailurePrecedence(t *testing.T) {
	usage := newUsageError(newRootCommand(), "missing argument")
	for _, tc := range []struct {
		name   string
		err    error
		code   string
		status int
	}{
		{"interrupt overrides a repair failure", withCode(codeRepairFailed, &interruption{143}), "interrupted", 143},
		{"usage overrides a command failure", withCode(codeInternal, usage), "usage", 2},
		{"outer code overrides the cause", withCode(codeRepairFailed, errInspectionFailed), "repair_failed", 1},
		{"uncoded wrapper preserves the cause", &detailedError{summary: "inspection failed", cause: errInspectionFailed}, "check_failed", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, format := range []outputFormat{formatText, formatJSON} {
				got, status := describeFailure(format, tc.err)
				if got.Code != tc.code || status != tc.status {
					t.Errorf("want %s and exit %d, got %s and exit %d", tc.code, tc.status, got.Code, status)
				}
			}
		})
	}
}
