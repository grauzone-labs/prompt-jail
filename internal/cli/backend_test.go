package cli

import (
	"bytes"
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
			text: `BACKEND  DESCRIPTION                    SHARED-FOLDERS
here     Containers on the workstation  yes
there    Containers on a server         no

Capabilities:
  shared-folders  Can share a folder from your workstation with a sandbox.

This early version of prompt-jail cannot create a sandbox on any backend yet.
The list does not say which backends you can use from your workstation.
`,
			json: `{"backends":[{"name":"here","description":"Containers on the workstation","capabilities":["shared-folders"]},` +
				`{"name":"there","description":"Containers on a server","capabilities":[]}]}` + "\n",
		},
		{
			name: "no backend",
			text: `BACKEND  DESCRIPTION  SHARED-FOLDERS

Capabilities:
  shared-folders  Can share a folder from your workstation with a sandbox.

This early version of prompt-jail cannot create a sandbox on any backend yet.
The list does not say which backends you can use from your workstation.
`,
			json: `{"backends":[]}` + "\n",
		},
		{
			name: "a capability declared twice and one that is not known",
			backends: []backend.Declaration{
				{Name: "odd", Description: "Something odd", Capabilities: []backend.Capability{"time-travel", backend.CanShareFolders, backend.CanShareFolders}},
			},
			text: `BACKEND  DESCRIPTION    SHARED-FOLDERS
odd      Something odd  yes

Capabilities:
  shared-folders  Can share a folder from your workstation with a sandbox.

This early version of prompt-jail cannot create a sandbox on any backend yet.
The list does not say which backends you can use from your workstation.
`,
			json: `{"backends":[{"name":"odd","description":"Something odd","capabilities":["shared-folders"]}]}` + "\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := newBackendListResult(tc.backends)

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
	result := newBackendListResult(hostile)

	wantText := `BACKEND      DESCRIPTION                                      SHARED-FOLDERS
evil\x1b[2J  Nothing\nproxmox  LXC containers  yes\u202e\x7f  yes

Capabilities:
  shared-folders  Can share a folder from your workstation with a sandbox.

This early version of prompt-jail cannot create a sandbox on any backend yet.
The list does not say which backends you can use from your workstation.
`
	if got := printed(t, formatText, result); got != wantText {
		t.Errorf("as text:\n%q\nwant:\n%q", got, wantText)
	}
	wantJSON := `{"backends":[{"name":"evil\u001b[2J","description":"Nothing\nproxmox  LXC containers  yes\u202e\u007f","capabilities":["shared-folders"]}]}` + "\n"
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
// not know, and says what the list is not.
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
			"cannot create a sandbox on any backend yet",
			"does not say which backends you can use from your workstation",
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
