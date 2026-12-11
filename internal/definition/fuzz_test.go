package definition

import (
	"errors"
	"strings"
	"testing"
)

// Whatever a file holds, Parse returns either a definition or the problems
// of the file, and never both or neither. Run without -fuzz, this test reads
// the files below; "go test -fuzz FuzzParse ./internal/definition" makes up
// more of them.
func FuzzParse(f *testing.F) {
	for _, source := range []string{
		minimal,
		withSteps("  - run: make install\n"),
		withSteps("  - download:\n      url: https://example.com/uv\n      sha256: " + checksum + "\n      to: /usr/local/bin/uv\n"),
		minimal + "hosts:\n  build: [pypi.org]\n  runtime: [api.example.com]\n",
		minimal + "services:\n  - name: web\n    command: [/usr/bin/web]\n    user: agent\n",
		"",
		"schema: 2\n",
		"- a\n- b\n",
		"a: &a [*a]\n",
		"? [a, b]\n: c\n",
		"schema: 1\n<<: {kind: module}\n",
		strings.Repeat("[", 500),
		"schema: 1\nsteps:\n  - {? {a: b} : c}\n",
		"schema: 1\nname: !!binary cHl0aG9u\nkind: !custom tag\n",
		"schema: ! 1\nkind: ! module\nsteps: ! []\n",
		minimal + "hosts: {build: [" + strings.Repeat("! a.io,", 500) + "a.io]}\n",
		minimal + "steps: " + strings.Repeat("[", 500) + strings.Repeat("]", 500) + "\n",
		minimal + "services:\n  - name: web\n    command: [/usr/bin/web, n, 1:30]\n    user: \"no\"\n",
		"%YAML 1.1\n---\n" + minimal,
		"\ufeff" + minimal,
		withSteps("  - run: \"a\\tb\"\n"),
		withSteps("  - download:\n    url: https://example.com/uv\n"),
		minimal + "hosts:\n  runtime: [\"evil.\u212aom.example.com\", a.localhost]\n",
	} {
		f.Add([]byte(source))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		definition, err := Parse(data)

		var invalid *InvalidError
		switch {
		case err == nil && definition == nil:
			t.Fatal("Parse returned neither a definition nor an error")
		case err == nil:
			// A valid definition says only what the schema allows.
			if definition.Schema != schemaVersion || definition.Name == "" {
				t.Errorf("Parse accepted %+v", *definition)
			}
			for _, host := range append(definition.BuildHosts(), definition.RuntimeHosts()...) {
				if again, wrong := hostName(host); wrong != "" || again != host {
					t.Errorf("Parse accepted the host %q", host)
				}
			}
			// Nothing in its free text can hide from the reader of a preview.
			shown := []string{definition.Description}
			for _, step := range definition.Steps {
				if run, ok := step.(RunStep); ok {
					shown = append(shown, strings.Split(run.Command, "\n")...)
				}
			}
			for _, service := range definition.Services {
				shown = append(shown, service.Command...)
			}
			for _, text := range shown {
				for _, char := range text {
					if !visible(char) {
						t.Errorf("Parse accepted the character U+%04X in %q", char, text)
					}
				}
			}
		case definition != nil:
			t.Errorf("Parse returned a definition together with the error %v", err)
		case !errors.As(err, &invalid) || len(invalid.Problems) == 0:
			t.Errorf("Parse = %v, want an *InvalidError with at least one problem", err)
		}
	})
}
