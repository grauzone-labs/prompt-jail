package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"runtime"
	"strings"
	"testing"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
)

func TestEveryKnownBackendHasAValidDeclarationAndANameOfItsOwn(t *testing.T) {
	names := map[string]bool{}
	for _, declared := range knownBackends() {
		if err := declared.Validate(); err != nil {
			t.Error(err)
		}
		if names[declared.Name] {
			t.Errorf("two backends are called %q, want every name once", declared.Name)
		}
		names[declared.Name] = true
	}
	if len(names) == 0 {
		t.Error("prompt-jail knows no backend, want at least one")
	}
}

const noDoctorChecksHint = `"prompt-jail doctor" cannot run checks in this version.
`

// These backends are made up, so that the list also shows what the
// backends of the program do not: no backend at all, and a declaration that
// names a capability twice and one that is not known.
func TestBackendListShowsWhatEachBackendDeclares(t *testing.T) {
	for _, tc := range []struct {
		name     string
		backends []backend.Declaration
		text     string
		json     string
	}{
		{
			name: "a backend with a capability and one without",
			backends: []backend.Declaration{
				{Name: "here", Description: "Containers on the workstation", Capabilities: []backend.Capability{backend.CanShareFolders}},
				{Name: "there", Description: "Containers on a server"},
			},
			text: `BACKEND  DESCRIPTION                    SHARED-FOLDERS  READINESS
here     Containers on the workstation  yes             unknown
there    Containers on a server         no              unknown

This version has no prerequisite checks, so readiness is unknown.
For manual checks, run "prompt-jail backend list --help".

Capabilities:
  shared-folders  Can share a folder from your workstation with a sandbox.

` + noDoctorChecksHint,
			json: `{"backends":[{"name":"here","description":"Containers on the workstation","capabilities":["shared-folders"],"readiness":"unknown"},` +
				`{"name":"there","description":"Containers on a server","capabilities":[],"readiness":"unknown"}]}` + "\n",
		},
		{
			name: "no backend",
			text: `BACKEND  DESCRIPTION  SHARED-FOLDERS  READINESS

This version has no prerequisite checks, so readiness is unknown.
For manual checks, run "prompt-jail backend list --help".

Capabilities:
  shared-folders  Can share a folder from your workstation with a sandbox.

` + noDoctorChecksHint,
			json: `{"backends":[]}` + "\n",
		},
		{
			name: "a capability declared twice and one that is not known",
			backends: []backend.Declaration{
				{Name: "odd", Description: "Something odd", Capabilities: []backend.Capability{"time-travel", backend.CanShareFolders, backend.CanShareFolders}},
			},
			text: `BACKEND  DESCRIPTION    SHARED-FOLDERS  READINESS
odd      Something odd  yes             unknown

This version has no prerequisite checks, so readiness is unknown.
For manual checks, run "prompt-jail backend list --help".

Capabilities:
  shared-folders  Can share a folder from your workstation with a sandbox.

` + noDoctorChecksHint,
			json: `{"backends":[{"name":"odd","description":"Something odd","capabilities":["shared-folders"],"readiness":"unknown"}]}` + "\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := uncheckedList(tc.backends)

			if got := printed(t, formatText, result); got != tc.text {
				t.Errorf("as text:\n%s\nwant:\n%s", got, tc.text)
			}
			if got := printed(t, formatJSON, result); got != tc.json {
				t.Errorf("as JSON:\n%s\nwant:\n%s", got, tc.json)
			}
		})
	}
}

// Today prompt-jail writes the name and the description of every backend
// itself. The list does not rely on that: it treats both as text that
// prompt-jail did not write, so that no character in them reaches the
// terminal as a control character, and none starts a line of its own.
func TestBackendListCannotSteerTheTerminalOrFakeALine(t *testing.T) {
	hostile := []backend.Declaration{{
		Name:         "evil\x1b[2J",
		Description:  "Nothing\nproxmox  LXC containers  yes\u202e\x7f",
		Capabilities: []backend.Capability{backend.CanShareFolders},
	}}
	result := uncheckedList(hostile)

	wantText := `BACKEND      DESCRIPTION                                      SHARED-FOLDERS  READINESS
evil\x1b[2J  Nothing\nproxmox  LXC containers  yes\u202e\x7f  yes             unknown

This version has no prerequisite checks, so readiness is unknown.
For manual checks, run "prompt-jail backend list --help".

Capabilities:
  shared-folders  Can share a folder from your workstation with a sandbox.

` + noDoctorChecksHint
	if got := printed(t, formatText, result); got != wantText {
		t.Errorf("as text:\n%q\nwant:\n%q", got, wantText)
	}
	wantJSON := `{"backends":[{"name":"evil\u001b[2J","description":"Nothing\nproxmox  LXC containers  yes\u202e\u007f","capabilities":["shared-folders"],"readiness":"unknown"}]}` + "\n"
	if got := printed(t, formatJSON, result); got != wantJSON {
		t.Errorf("as JSON:\n%q\nwant:\n%q", got, wantJSON)
	}
}

// printed returns what print writes for the result in the format.
func printed(t *testing.T, format outputFormat, r result) string {
	t.Helper()
	var out bytes.Buffer
	if err := (&globalOptions{output: format}).print(&out, r); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// "backend list" shows the meaning beside the name of the capability, on a
// line of at most 80 characters.
func TestEveryKnownCapabilityIsExplainedInOneShortSentence(t *testing.T) {
	for _, capability := range backend.KnownCapabilities() {
		meaning := capabilityMeaning[capability]
		line := "  " + string(capability) + "  " + meaning
		if !strings.HasPrefix(meaning, "Can ") || !strings.HasSuffix(meaning, ".") || len(line) > 80 {
			t.Errorf(`the capability %q is explained as %q, want a sentence that starts with "Can " and fits a line of 80 characters with the name before it`, string(capability), meaning)
		}
	}
	if len(capabilityMeaning) != len(backend.KnownCapabilities()) {
		t.Errorf("%d capabilities are explained, want the %d known ones and no other", len(capabilityMeaning), len(backend.KnownCapabilities()))
	}
}

// The help of the two backend commands explains the words a new user does
// not know, and explains readiness.
func TestHelpOfTheBackendCommandsExplainsItsWords(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want []string
	}{
		{[]string{"backend", "--help"}, []string{"A backend is a technology that runs sandboxes"}},
		{[]string{"backend", "list", "--help"}, []string{
			"A backend is a technology that runs sandboxes",
			"A capability is something a backend can\ndo",
			"Your\nworkstation is the machine you run prompt-jail on",
			"Readiness includes the shared workstation checks",
			"the backend has no checks of its own",
			"Use the first matching result",
			"Check prerequisites by hand",
			"software vendor's documentation",
			"The list exits 0 for all three results.",
		}},
	} {
		help := execute(tc.args)
		for _, want := range tc.want {
			if help.exitCode != 0 || !strings.Contains(help.stdout, want) {
				t.Errorf("%q = %+v, want help that says %q", tc.args, help, want)
			}
		}
	}
}

func TestBackendReadiness(t *testing.T) {
	ok := checkResult("Tool", backend.PrerequisiteOK, "Present.", "")
	missing := checkResult("Setting", backend.PrerequisiteMissing, "Missing.", "Enable it.")
	outdated := checkResult("Version", backend.PrerequisiteOutdated, "Too old.", "Upgrade.")
	broken := backend.PrerequisiteCheck{Name: "Broken"}
	for _, tc := range []struct {
		name          string
		shared, local []backend.PrerequisiteCheck
		want          string
		hint          string
	}{
		{"ready", []backend.PrerequisiteCheck{ok}, []backend.PrerequisiteCheck{ok}, "ready", ""},
		{"missing", nil, []backend.PrerequisiteCheck{missing}, "needs_setup", "prompt-jail setup --backend podman"},
		{"shared", []backend.PrerequisiteCheck{outdated}, []backend.PrerequisiteCheck{ok}, "needs_setup", "prompt-jail setup --backend podman"},
		{"shared error", []backend.PrerequisiteCheck{broken}, []backend.PrerequisiteCheck{missing}, "unknown", "prompt-jail setup --backend podman"},
		{"backend error", []backend.PrerequisiteCheck{missing}, []backend.PrerequisiteCheck{broken}, "unknown", "prompt-jail setup --backend podman"},
		{"no checks", []backend.PrerequisiteCheck{ok}, nil, "unknown", "prompt-jail doctor"},
		{"missing shared prerequisite without backend checks", []backend.PrerequisiteCheck{missing}, nil, "unknown", "prompt-jail doctor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := knownBackends()
			for i := range b {
				b[i].DefaultSetupOn = setupDefault{}
			}
			if tc.local != nil {
				b[0].DefaultSetupOn.goos = runtime.GOOS
			}
			b[0].Prerequisites = tc.local
			runList := func(format string) string {
				root := newRootCommandWithPrerequisites(prerequisiteRegistry{backends: b, shared: tc.shared}, prepareSetupPrompt)
				got := executeOn(root, []string{"backend", "list", "--output", format})
				if got.exitCode != 0 || got.stderr != "" {
					t.Fatalf("backend list: %+v", got)
				}
				return got.stdout
			}
			var result struct{ Backends []struct{ Readiness string } }
			raw := runList("json")
			if json.Unmarshal([]byte(raw), &result) != nil || len(result.Backends) != 3 || result.Backends[0].Readiness != tc.want || result.Backends[1].Readiness != "unknown" || strings.Contains(raw, "prompt-jail") {
				t.Errorf("want %s and no hint: %s", tc.want, raw)
			}
			text := runList("text")
			if tc.want == "ready" && !strings.Contains(text, "Only shared workstation checks apply to wslc, proxmox.") {
				t.Errorf("missing reason for unknown readiness alongside a ready backend: %s", text)
			}
			if !strings.Contains(text, "READINESS") || !strings.Contains(text, strings.ReplaceAll(tc.want, "_", " ")) || !strings.Contains(text, tc.hint) || (tc.hint == "" && strings.Contains(text, "prompt-jail")) {
				t.Errorf("want %s, hint %q: %s", tc.want, tc.hint, text)
			}
		})
	}
}

func uncheckedList(declarations []backend.Declaration) backendListResult {
	var backends []backendRegistration
	for _, d := range declarations {
		backends = append(backends, backendRegistration{Declaration: d})
	}
	return prerequisiteRegistry{backends: backends}.listBackends(context.Background(), runtime.GOOS)
}

func TestGuidanceTracksAvailableChecks(t *testing.T) {
	b := knownBackends()
	for i := range b {
		b[i].DefaultSetupOn = setupDefault{}
	}
	b[0].DefaultSetupOn.goos = runtime.GOOS
	b[1].Prerequisites = []backend.PrerequisiteCheck{checkResult("Tool", backend.PrerequisiteMissing, "Missing.", "Install it.")}
	run := func(args ...string) execution {
		return executeOn(newRootCommandWithPrerequisites(prerequisiteRegistry{backends: b}, prepareSetupPrompt), args)
	}
	got := run("backend", "list")
	if got.exitCode != 0 || strings.Contains(got.stdout, "This version has no prerequisite checks") ||
		!strings.Contains(got.stdout, "No prerequisite checks are available for podman, proxmox.") ||
		!strings.HasSuffix(got.stdout, "\"prompt-jail setup --backend podman\" cannot run checks in this version.\n") {
		t.Errorf("want hint specific to the unchecked default: %+v", got)
	}
	help := run("setup", "--help")
	if help.exitCode != 0 || !strings.Contains(help.stdout, "No prerequisite checks are available for podman, proxmox.") || !strings.Contains(help.stdout, "software vendor's documentation") {
		t.Error("setup help should name only the backends with no checks")
	}

	requireFailure(t, run("setup", "--dry-run", "--output=json"), "no_checks", 1)
	// Adding the default backend's checks must update every path without
	// changing the CLI or waiting for the other backends to have checks.
	b[0].Prerequisites = b[1].Prerequisites
	if got := run("backend", "list"); got.exitCode != 0 || !strings.Contains(got.stdout, "review available fixes") || strings.Contains(got.stdout, "backend list --help") {
		t.Errorf("want the setup command now that checks apply: %+v", got)
	}
	if help := run("setup", "--help"); !strings.Contains(help.stdout, "No prerequisite checks are available for proxmox.") {
		t.Error("setup help still includes a backend that has checks")
	}
	if got := run("setup", "--dry-run", "--output=json"); got.exitCode != 0 || !strings.Contains(got.stdout, `"plan":`) {
		t.Errorf("want a preview for the default backend: %+v", got)
	}
	got = run("setup", "--output=json")
	requireFailure(t, got, "confirmation_required", 1)
	if strings.Contains(got.stdout, "no_checks") {
		t.Errorf("setup still reports unavailable checks: %+v", got)
	}
}

func TestReadinessWithOnlySharedChecks(t *testing.T) {
	b := knownBackends()[:1]
	b[0].DefaultSetupOn.goos = runtime.GOOS
	shared := checkResult("Tool", backend.PrerequisiteMissing, "Missing.", "Install it.")
	registry := prerequisiteRegistry{backends: b, shared: []backend.PrerequisiteCheck{shared}}
	list := func(args ...string) execution {
		return executeOn(newRootCommandWithPrerequisites(registry, prepareSetupPrompt), append([]string{"backend", "list"}, args...))
	}
	if got := list(); got.exitCode != 0 || !strings.Contains(got.stdout, "unknown") ||
		!strings.Contains(got.stdout, "Only shared workstation checks apply to podman.") ||
		!strings.Contains(got.stdout, "prompt-jail backend list --help") ||
		!strings.Contains(got.stdout, "prompt-jail setup --backend podman") || !strings.Contains(got.stdout, "review available fixes") || strings.Contains(got.stdout, "podman --help") {
		t.Errorf("want both manual guidance and setup for shared prerequisites: %+v", got)
	}
	b[0].DefaultSetupOn = setupDefault{}
	if got := list(); got.exitCode != 0 || !strings.Contains(got.stdout, "prompt-jail backend list --help") ||
		!strings.Contains(got.stdout, `Run "prompt-jail doctor"`) {
		t.Errorf("want manual guidance and doctor on a system without a setup default: %+v", got)
	}
	if got := list("--help"); got.exitCode != 0 || strings.Contains(got.stdout, "This version has no prerequisite checks") {
		t.Errorf("help misrepresents available checks: %+v", got)
	}
}

func TestBackendListNamesTheCommandForEachOperatingSystem(t *testing.T) {
	registry := prerequisiteRegistry{backends: knownBackends()}
	for _, tc := range []struct{ system, command string }{
		{"linux", "prompt-jail setup --backend podman"},
		{"windows", "prompt-jail setup --backend wslc"},
		{"darwin", "prompt-jail doctor"},
	} {
		t.Run(tc.system, func(t *testing.T) {
			result := registry.listBackends(t.Context(), tc.system)
			parts := strings.Split(result.text(), "\n\n")
			hint := parts[len(parts)-1]
			if !strings.Contains(hint, `"`+tc.command+`"`) || strings.Contains(hint, "\n") || strings.Contains(hint, "--help") || len(hint) > 80 {
				t.Errorf("want the bare command %q on one line, got %q", tc.command, hint)
			}
			if !strings.Contains(result.text(), `"prompt-jail backend list --help"`) {
				t.Error("missing separate pointer to vendor documentation")
			}
			if raw := printed(t, formatJSON, result); strings.Contains(raw, "prompt-jail") || strings.Contains(raw, "No prerequisite checks") {
				t.Errorf("JSON included human guidance: %s", raw)
			}
		})
	}
}

func TestManualChecksLinkToRegisteredVendors(t *testing.T) {
	for _, cmd := range [][]string{{"backend", "list", "--help"}, {"setup", "--help"}, {"doctor", "--help"}} {
		help := execute(cmd)
		if help.exitCode != 0 || help.stderr != "" || !strings.Contains(help.stdout, "software versions") {
			t.Errorf("%q should explain manual checks: %+v", cmd, help)
		}
		for _, b := range knownBackends() {
			if !strings.Contains(help.stdout, b.Description) || !strings.HasPrefix(b.DocumentationURL, "https://") || !strings.Contains(help.stdout, b.DocumentationURL) {
				t.Errorf("%q should identify the platform and vendor documentation for %s", cmd, b.Name)
			}
		}
	}
}

func TestManualHintIsSeparatedFromTheTableWithoutANote(t *testing.T) {
	result := backendListResult{hints: readinessHints{manual: "Check by hand."}}
	if got := result.text(); !strings.Contains(got, "\n\nCheck by hand.\n") {
		t.Errorf("missing blank line before the manual hint: %q", got)
	}
}
