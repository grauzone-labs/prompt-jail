package definition

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// minimal is the smallest definition that is valid: the five fields every
// definition needs. Tests add to it what they are about.
const minimal = `schema: 1
kind: module
name: python
version: "3.12"
description: Python with pip and virtual environments
`

// problemsOf reads a definition that must be refused and returns what is
// wrong with it, one "line N: message" per problem.
func problemsOf(t *testing.T, source string) []string {
	t.Helper()
	got, err := Parse([]byte(source))
	var invalid *InvalidError
	if !errors.As(err, &invalid) {
		t.Fatalf("Parse = %+v, %v; want an *InvalidError", got, err)
	}
	if got != nil {
		t.Errorf("Parse returned a definition together with the error: %+v", got)
	}
	var problems []string
	for _, problem := range invalid.Problems {
		problems = append(problems, problem.String())
	}
	return problems
}

// wantProblems fails the test unless the definition in source is refused
// with exactly the problems in want.
func wantProblems(t *testing.T, source string, want ...string) {
	t.Helper()
	if got := problemsOf(t, source); !slices.Equal(got, want) {
		t.Errorf("problems:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

// mustParse reads a definition that must be valid.
func mustParse(t *testing.T, source string) *Definition {
	t.Helper()
	got, err := Parse([]byte(source))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return got
}

func TestDefinitionIsReadFromYAML(t *testing.T) {
	got := mustParse(t, minimal)

	if got.Schema != 1 || got.Kind != KindModule || got.Name != "python" || got.Version != "3.12" ||
		got.Description != "Python with pip and virtual environments" {
		t.Errorf("Parse = %+v, want schema 1, the module python in version 3.12 with its description", *got)
	}
}

func TestSpacingProblemGivesARepairWithoutShowingPossibleCredentials(t *testing.T) {
	for _, tc := range []struct{ name, description, repair string }{
		{"leading space", " Maintainer: team@example.com", "Remove spaces from the start of the value"},
		{"trailing spaces", "Maintainer: team@example.com  ", "Remove spaces from the end of the value"},
		{"spaces between words", "Maintainer:  team@example.com", "Replace consecutive spaces with a single space"},
		{"leading and repeated spaces", " Maintainer:  team@example.com", "Remove spaces from the start of the value. Replace consecutive spaces with a single space"},
		{"spaces at both ends", " Maintainer: team@example.com ", "Remove spaces from both ends of the value"},
		{"all three spacing faults", " Maintainer:  team@example.com ", "Remove spaces from both ends of the value. Replace consecutive spaces with a single space"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := strings.Replace(minimal, "description: Python with pip and virtual environments", `description: "`+tc.description+`"`, 1)
			wantProblems(t, source, `line 5: field "description" must hold single spaces between its words and none at its start or end. `+tc.repair)
		})
	}
}

func TestLongTagOnFirstMappingKeyDoesNotExposeCredentials(t *testing.T) {
	const user = "private-user"
	const password = "private-password"
	tag := "!<https://" + user + ":" + password + strings.Repeat("x", 100) + "@example.com/uv> "
	for _, tc := range []struct{ name, source string }{
		{"top level", tag + minimal},
		{"download field", withSteps("  - download:\n      " + tag + "url: https://example.com/uv\n")},
		{"step type", withSteps("  - " + tag + "download:\n      url: https://example.com/uv\n")},
		{"escaped separator", strings.Replace(tag, "@", "%40", 1) + minimal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.source))
			if err == nil {
				t.Fatal("Parse must reject the tagged key")
			}
			message := err.Error()
			if strings.Contains(message, user) || strings.Contains(message, password) {
				t.Error("Parse exposed an address credential")
			}
			if !strings.Contains(message, "the YAML tag [value omitted to protect credentials]") {
				t.Error("Parse did not identify the tag and explain its omission")
			}
		})
	}
}

func TestEveryKindOfComponentHasADefinition(t *testing.T) {
	for _, kind := range []Kind{KindModule, KindAgent, KindTool} {
		got := mustParse(t, strings.Replace(minimal, "kind: module", "kind: "+string(kind), 1))

		if got.Kind != kind {
			t.Errorf("kind = %q, want %q", got.Kind, kind)
		}
	}
}

func TestUnknownFieldIsRejectedWithItsLineAndTheKnownFields(t *testing.T) {
	wantProblems(t, minimal+"licence: MIT\n",
		`line 6: unknown field "licence" in a definition; its fields are schema, kind, name, version, description, steps, services and hosts`)
}

func TestEveryProblemIsReportedInTheOrderOfTheLines(t *testing.T) {
	wantProblems(t, `schema: 1
colour: blue
kind: plugin
name: python
version: "3.12"
description: Python
size: large
`,
		`line 2: unknown field "colour" in a definition; its fields are schema, kind, name, version, description, steps, services and hosts`,
		`line 3: field "kind" must be "module", "agent" or "tool"; it is "plugin"`,
		`line 7: unknown field "size" in a definition; its fields are schema, kind, name, version, description, steps, services and hosts`)
}

func TestKindThatLooksLikeABooleanGetsTheAllowedKinds(t *testing.T) {
	wantProblems(t, strings.Replace(minimal, "kind: module", "kind: no", 1),
		`line 2: field "kind" must be "module", "agent" or "tool"; it is "no"`)
}

// YAML allows a list or a set of fields where a name stands.
func TestFieldWhoseNameIsNotOneWordIsRejected(t *testing.T) {
	wantProblems(t, minimal+"? [steps, hosts]\n: none\n",
		`line 6: the name of a field in a definition must be one word; its fields are schema, kind, name, version, description, steps, services and hosts`)
}

func TestFieldThatIsSetTwiceIsRejected(t *testing.T) {
	wantProblems(t, minimal+"name: ruby\n",
		`line 6: field "name" is set a second time; it is already set on line 3`)
}

// A caller that only prints the error still learns every problem.
func TestErrorOfAnInvalidDefinitionNamesEveryProblem(t *testing.T) {
	_, err := Parse([]byte(minimal + "licence: MIT\nname: ruby\n"))

	want := `not a valid definition: line 6: unknown field "licence" in a definition; its fields are schema, kind, name, version, description, steps, services and hosts; ` +
		`line 7: field "name" is set a second time; it is already set on line 3`
	if err == nil || err.Error() != want {
		t.Errorf("error = %v, want %s", err, want)
	}
}

func TestMissingFieldIsRejected(t *testing.T) {
	for _, field := range []string{"kind", "name", "version", "description"} {
		t.Run(field, func(t *testing.T) {
			var kept []string
			for _, line := range strings.SplitAfter(minimal, "\n") {
				if !strings.HasPrefix(line, field+":") {
					kept = append(kept, line)
				}
			}

			wantProblems(t, strings.Join(kept, ""), `line 1: a definition needs the field "`+field+`"`)
		})
	}
}

// The schema is a public interface with a version. A definition written for
// another version may mean something else by the same fields, so nothing
// else in it is judged: the line with "colour" is no problem here.
func TestDefinitionOfAnotherSchemaVersionIsRejected(t *testing.T) {
	const purpose = `a definition names the version of the schema it is written in, and this prompt-jail reads schema 1: write "schema: 1"`
	const noVersion = `line 1: field "schema" must be a whole number such as 1, without sign, quotes or leading zeros; ` + purpose
	for _, tc := range []struct {
		name   string
		source string
		want   string
	}{
		{
			name:   "newer",
			source: "schema: 2\nkind: module\ncolour: blue\n",
			want:   `line 1: schema 2 is newer than this prompt-jail, which reads schema 1; update prompt-jail to use this definition`,
		},
		{
			name:   "none",
			source: "kind: module\nname: python\nversion: \"3.12\"\ndescription: Python\ncolour: blue\n",
			want:   `line 1: the field "schema" is missing, and every other problem of the file is left out until it is there: ` + purpose,
		},
		{
			name:   "mistyped",
			source: "kind: module\nshema: 1\ncolour: blue\n",
			want:   `line 2: unknown field "shema"; did you mean "schema"? Every other problem of the file is left out until this is put right: ` + purpose,
		},
		{
			name:   "in quotes",
			source: "schema: \"1\"\ncolour: blue\n",
			want:   `line 1: field "schema" must be a number, but in quotes it is text; write it without quotes: schema: 1`,
		},
		{
			name:   "tagged number",
			source: "schema: !!int 1\ncolour: blue\n",
			want:   `line 1: field "schema" has the YAML tag "!!int". Remove the tag from the schema version`,
		},
		{
			name:   "bare tag",
			source: "schema: ! 1\ncolour: blue\n",
			want:   `line 1: field "schema" has the YAML tag "!". Remove the tag from the schema version`,
		},
		{name: "zero", source: "schema: 0\ncolour: blue\n", want: noVersion},
		{name: "fraction", source: "schema: 1.0\ncolour: blue\n", want: noVersion},
		{name: "text", source: "schema: one\ncolour: blue\n", want: noVersion},
		{name: "a list", source: "schema: [1]\ncolour: blue\n", want: noVersion},
		// YAML reads these as the number 1 too; a schema version has one way
		// to be written.
		{name: "leading zero", source: "schema: 01\ncolour: blue\n", want: noVersion},
		{name: "sign", source: "schema: +1\ncolour: blue\n", want: noVersion},
		{name: "hexadecimal", source: "schema: 0x1\ncolour: blue\n", want: noVersion},
		{name: "underscore", source: "schema: 1_0\ncolour: blue\n", want: noVersion},
		{name: "too large", source: "schema: 99999999999999999999\ncolour: blue\n", want: noVersion},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantProblems(t, tc.source, tc.want)
		})
	}
}

// YAML reads 3.10 without quotes as the number 3.1. A value that is meant as
// text is therefore refused unless YAML reads it as text.
func TestTextThatYAMLReadsAsSomethingElseIsRejectedWithTheFix(t *testing.T) {
	wantProblems(t, strings.Replace(minimal, `version: "3.12"`, "version: 3.10", 1),
		`line 4: field "version" must be text. YAML interprets this unquoted value as a number. Write "3.10" with the quotes`)
	wantProblems(t, strings.Replace(minimal, "name: python", "name: true", 1),
		`line 3: field "name" must be text. YAML interprets this unquoted value as a boolean. Write "true" with the quotes`)
	wantProblems(t, strings.Replace(minimal, "name: python", "name:", 1),
		`line 3: field "name" has no value. Give it a value`)
	wantProblems(t, strings.Replace(minimal, "name: python", "name: [python]", 1),
		`line 3: field "name" must be text, not a list`)
	wantProblems(t, strings.Replace(minimal, "description: Python with pip and virtual environments", "description: <<", 1),
		`line 5: field "description" must be text. YAML interprets this unquoted value as something other than text. Write "<<" with the quotes`)
	wantProblems(t, strings.Replace(minimal, `version: "3.12"`, "version: 2026-12-10", 1),
		`line 4: field "version" must be text. YAML interprets this unquoted value as a date. Write "2026-12-10" with the quotes`)
	wantProblems(t, strings.Replace(minimal, "description: Python with pip and virtual environments", "description: "+strings.Repeat("9", 81), 1),
		`line 5: field "description" must be text. YAML interprets this unquoted value as a number. Write the value in quotes`)
}

func TestOptionalFieldsWithNoValueCanBeLeftOut(t *testing.T) {
	wantProblems(t, minimal+"steps:\nservices:\nhosts:\n",
		`line 6: field "steps" has no value. Give it a value or leave it out`,
		`line 7: field "services" has no value. Give it a value or leave it out`,
		`line 8: field "hosts" has no value. Give it a value or leave it out`)
	wantProblems(t, minimal+"hosts:\n  build:\n  runtime:\n",
		`line 7: field "build" has no value. Give it a value or leave it out`,
		`line 8: field "runtime" has no value. Give it a value or leave it out`)
	wantProblems(t, withSteps("  - files:\n      - from: config\n        to: /etc/config\n        mode:\n"),
		`line 10: field "mode" has no value. Give it a value or leave it out`)
}

// YAML 1.1, which many programs still follow, reads more values as true,
// false or a number than this package does. Without quotes, such a value
// would mean one thing here and another there.
func TestValueThatOtherProgramsReadAsSomethingElseNeedsQuotes(t *testing.T) {
	wantProblems(t, strings.Replace(minimal, `version: "3.12"`, "version: 1e999", 1),
		`line 4: field "version" must be text. Some YAML readers interpret this unquoted value as a number. Write "1e999" with the quotes`)
	if got := mustParse(t, strings.Replace(minimal, `version: "3.12"`, `version: "1e999"`, 1)); got.Version != "1e999" {
		t.Errorf("quoted version = %q, want 1e999", got.Version)
	}
	wantProblems(t, strings.Replace(minimal, "Python with pip and virtual environments", "1e"+strings.Repeat("9", 81), 1),
		`line 5: field "description" must be text. Some YAML readers interpret this unquoted value as a number. Write the value in quotes`)
	for _, word := range []string{"yes", "No", "ON", "off", "y", "n"} {
		wantProblems(t, strings.Replace(minimal, "description: Python with pip and virtual environments", "description: "+word, 1),
			`line 5: field "description" must be text. Some YAML readers interpret this unquoted value as a boolean. Write "`+word+`" with the quotes`)
	}
	// In YAML 1.1, 1:30 is 90: a number in base 60.
	wantProblems(t, withSteps("  - packages:\n      - name: jq\n        version: 1:30\n"),
		`line 9: field "version" must be text. Some YAML readers interpret this unquoted value as a number. Write "1:30" with the quotes`)
	wantProblems(t, minimal+"services:\n  - name: web\n    command: [/usr/bin/web, n, -1:59:59.5]\n    user: \"no\"\n",
		`line 8: an argument of a service must be text. Some YAML readers interpret this unquoted value as a boolean. Write "n" with the quotes`,
		`line 8: an argument of a service must be text. Some YAML readers interpret this unquoted value as a number. Write "-1:59:59.5" with the quotes`)

	quoted := mustParse(t, strings.Replace(minimal, "description: Python with pip and virtual environments", `description: "yes"`, 1)+
		"steps:\n  - packages:\n      - name: jq\n        version: '1:30'\n")
	if quoted.Description != "yes" || !reflect.DeepEqual(quoted.Steps, []Step{PackagesStep{Packages: []Package{{Name: "jq", Version: "1:30"}}}}) {
		t.Errorf("Parse = %+v, want the description yes and the package jq in version 1:30", *quoted)
	}
}

func TestNumberThatOverflowsTheYAMLDecoderNeedsQuotes(t *testing.T) {
	for _, value := range []string{
		"0b" + strings.Repeat("1", 65),
		"-0b_" + strings.Repeat("1", 65),
		"0B" + strings.Repeat("1", 65),
		"-0x8000000000000001",
		"+0x_FFFFFFFFFFFFFFFFF",
		"0x1_0000_0000_0000_0000",
		"-0o" + strings.Repeat("7", 30),
		"0o_" + strings.Repeat("7", 30),
		"1_2.0e+999",
	} {
		t.Run(value, func(t *testing.T) {
			source := strings.Replace(minimal, "Python with pip and virtual environments", value, 1)
			wantProblems(t, source, fmt.Sprintf(`line 5: field "description" must be text. Some YAML readers interpret this unquoted value as a number. Write %q with the quotes`, value))
			quoted := strings.Replace(source, value, fmt.Sprintf("%q", value), 1)
			if got := mustParse(t, quoted).Description; got != value {
				t.Errorf("quoted description = %q, want %q", got, value)
			}
		})
	}
	mustParse(t, strings.Replace(minimal, "Python with pip and virtual environments", "0b102", 1))
}

func TestFieldAtTheTopLevelGetsAdviceAboutItsPlace(t *testing.T) {
	wantProblems(t, minimal+"hosts:\n  build: []\nruntime: [api.example.com]\n",
		`line 8: unknown field "runtime" in a definition. Indent it under "hosts"`)
	wantProblems(t, withSteps("  - download:\n      url: https://example.com/tool\n      sha256: "+checksum+"\nto: /usr/local/bin/tool\n"),
		`line 7: a download step needs the field "to"`,
		`line 10: unknown field "to" in a definition. Steps of type download or files accept this field. Indent it within the step`)
	wantProblems(t, minimal+"lockfile: package-lock.json\n",
		`line 6: unknown field "lockfile" in a definition. Steps of type npm or pip accept this field. Indent it within the step`)
}

// Quotes alone do not make every value valid that YAML reads as a number.
// Such a value gets the message about its form, so that the author need not
// put two mistakes right one after the other.
func TestValueThatQuotesWouldNotMakeValidGetsTheMessageAboutItsForm(t *testing.T) {
	wantProblems(t, withSteps("  - npm:\n      package: typescript\n      version: 5.6\n      lockfile: package-lock.json\n"),
		`line 9: field "version" must be one exact version of an npm package, such as "5.6.2" or "5.6.2-beta.1"; it is "5.6"`)
	wantProblems(t, strings.Replace(minimal, "name: python", "name: 1e3.5", 1),
		`line 3: field "name" must be 1 to 63 lower-case letters from a to z, digits and hyphens, and must not start or end with a hyphen; it is "1e3.5"`)
	wantProblems(t, strings.Replace(minimal, "name: python", "name: 1e3", 1),
		`line 3: field "name" must be text. YAML interprets this unquoted value as a number. Write "1e3" with the quotes`)
}

func TestNamesAndVersionsThatBreakTheirFormAreRejected(t *testing.T) {
	for _, tc := range []struct {
		field, value string
		want         string
	}{
		{"name", "Python", `line 3: field "name" must be 1 to 63 lower-case letters from a to z, digits and hyphens, and must not start or end with a hyphen; it is "Python"`},
		{"name", "our tools", `line 3: field "name" must be 1 to 63 lower-case letters from a to z, digits and hyphens, and must not start or end with a hyphen; it is "our tools"`},
		{"name", "-python", `line 3: field "name" must be 1 to 63 lower-case letters from a to z, digits and hyphens, and must not start or end with a hyphen; it is "-python"`},
		{"name", strings.Repeat("a", 64), `line 3: field "name" must be 1 to 63 lower-case letters from a to z, digits and hyphens, and must not start or end with a hyphen; it is "` + strings.Repeat("a", 64) + `"`},
		// A long value is cut, so that it does not bury the message.
		{"name", strings.Repeat("a", 500), `line 3: field "name" must be 1 to 63 lower-case letters from a to z, digits and hyphens, and must not start or end with a hyphen; it is "` + strings.Repeat("a", 80) + `" and 420 more characters`},
		{"version", `"1.0 beta"`, `line 4: field "version" must start with a letter or digit and hold at most 64 characters drawn from ASCII letters, digits and . _ + ~ -; it is "1.0 beta"`},
		{"version", strings.Repeat("1", 90), `line 4: field "version" must start with a letter or digit and hold at most 64 characters drawn from ASCII letters, digits and . _ + ~ -; it is "` + strings.Repeat("1", 80) + `" and 10 more characters`},
		{"description", `""`, `line 5: field "description" is empty. Give it a value`},
		{"description", `"` + strings.Repeat("x", 201) + `"`, `line 5: field "description" is 201 characters long; the limit is 200`},
	} {
		t.Run(tc.field+" "+tc.value, func(t *testing.T) {
			var lines []string
			for _, line := range strings.SplitAfter(minimal, "\n") {
				if strings.HasPrefix(line, tc.field+":") {
					line = tc.field + ": " + tc.value + "\n"
				}
				lines = append(lines, line)
			}

			wantProblems(t, strings.Join(lines, ""), tc.want)
		})
	}
}

// A character that cannot be seen could make a definition say one thing to
// its reader and another to the program that runs its steps.
func TestCharacterThatCannotBeSeenIsRejected(t *testing.T) {
	for name, char := range map[string]rune{
		"an escape, which steers a terminal":         '\x1b',
		"a carriage return":                          '\r',
		"a space of zero width":                      '\u200b',
		"a space that is not the ordinary one":       '\u00a0',
		"an override of the direction of the text":   '\u202e',
		"a byte-order mark":                          '\ufeff',
		"a tag character":                            '\U000e0041',
		"a letter that is shown as a blank":          '\u3164',
		"another letter that is shown as a blank":    '\uffa0',
		"a symbol that is shown as a blank":          '\u2800',
		"a mark that picks a variant of a character": '\ufe0f',
		"a mark that joins nothing":                  '\u034f',
	} {
		t.Run(name, func(t *testing.T) {
			description := fmt.Sprintf(`description: "Python%swith pip"`, fmt.Sprintf(`\U%08x`, char))

			wantProblems(t, strings.Replace(minimal, "description: Python with pip and virtual environments", description, 1),
				fmt.Sprintf(`line 5: field "description" holds the character U+%04X, which falls outside the printable text rules for a definition. Remove it`, char))
		})
	}
}

// With ">" or "|" in front, a value keeps its line breaks or has its lines
// joined into one; either way the file shows several lines where the
// definition holds one.
func TestTextOverSeveralLinesIsRejectedWhereOneLineIsMeant(t *testing.T) {
	const want = `line 5: field "description" must be one line; write the value on one line, without ">" or "|" in front`
	for name, description := range map[string]string{
		"folded":                         "description: >\n  Python with pip\n",
		"literal":                        "description: |\n  Python\n  with pip\n",
		"folded, without the last break": "description: >-\n  Python\n  with pip\n",
		"literal, of one line":           "description: |-\n  Python with pip\n",
		"escaped":                        `description: "Python\nwith pip"` + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			wantProblems(t, strings.Replace(minimal, "description: Python with pip and virtual environments\n", description, 1), want)
		})
	}
}

// YAML itself lets a value go on in the next line and joins the two with a
// space. The file then shows what the definition holds, word for word.
func TestValueThatGoesOnInTheNextLineIsOneLine(t *testing.T) {
	got := mustParse(t, strings.Replace(minimal, "description: Python with pip and virtual environments\n", "description: Python with pip\n  and virtual environments\n", 1))

	if got.Description != "Python with pip and virtual environments" {
		t.Errorf("description = %q, want the two lines joined with a space", got.Description)
	}
}

// A tab looks like spaces. In a command it separates two words, where the
// two characters "\t" that a preview would show for it do not.
func TestTabIsRejectedInEveryText(t *testing.T) {
	wantProblems(t, strings.Replace(minimal, "description: Python with", `description: "Python\twith`, 1)+`"`,
		`line 5: field "description" holds a tab, which looks like spaces but is another character; write spaces instead`)
	wantProblems(t, withSteps(`  - run: "rm -rf /tmp/build\t/home/agent"`+"\n"),
		`line 7: line 1 of the text of a run step holds a tab, which looks like spaces but is another character; write spaces instead`)
	wantProblems(t, withSteps("  - run: |\n      make\n      \tmake install\n"),
		`line 9: this line of a run step holds a tab, which looks like spaces but is another character; write spaces instead`)
}

// Runs of spaces could push the end of a description out of sight.
func TestDescriptionHoldsSingleSpaces(t *testing.T) {
	for _, description := range []string{`"Python  with pip"`, `" Python"`, `"Python "`} {
		t.Run(description, func(t *testing.T) {
			wantProblems(t, strings.Replace(minimal, "description: Python with pip and virtual environments", "description: "+description, 1),
				`line 5: field "description" must hold single spaces between its words and none at its start or end. Check `+description)
		})
	}
}

func TestFileThatIsNotOneYAMLMappingIsRejected(t *testing.T) {
	for _, tc := range []struct {
		name   string
		source string
		want   string
	}{
		{"empty", "", `the file is empty`},
		{"only a comment", "# nothing here\n", `the file is empty`},
		{"only a document marker", "---\n", `the file is empty`},
		{"a list", "- schema: 1\n", `line 1: a definition must be a set of fields, each written as "field: value" (the fields schema, kind, name, version, description, steps, services and hosts), not a list`},
		{"text", "hello\n", `line 1: a definition must be a set of fields, each written as "field: value" (the fields schema, kind, name, version, description, steps, services and hosts), not a single value`},
		{"two documents", minimal + "---\n" + minimal, `line 6: the file holds a second YAML document after "---"; a file holds one definition`},
		{"too large", minimal + "# " + strings.Repeat("x", MaxSize) + "\n", `the file is larger than 1 MiB, the limit for a definition`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantProblems(t, tc.source, tc.want)
		})
	}
}

// The middle of the message is the YAML library's, which names what its
// parser expected. The line is where the library gave up; for a bracket
// that is never closed, that is the line on which the value around it
// starts.
func TestFileThatIsNotYAMLIsRejectedWithWhereToLook(t *testing.T) {
	const advice = `Indent with spaces. Put a space after the colon before an inline value, as in "name: value". Check for missing closing quotes or brackets. Quote values containing ": " or " #", or starting with characters such as "@", "*", ">" or "%"`
	const hint = `. Check this line, the line before it and the next few lines for indentation mistakes. If a quote is unclosed, its opening quote can be several lines earlier. ` + advice
	for name, tc := range map[string]struct{ source, start string }{
		"an open bracket":          {"schema: 1\nkind: [module\n", "line 1: the file is not valid YAML ("},
		"a value that starts @":    {minimal + "steps:\n  - npm:\n      package: @example/lint\n", "line 8: the file is not valid YAML ("},
		"a line indented wrongly":  {"schema: 1\nkind: module\n name: python\n", "line 3: the file is not valid YAML ("},
		"a colon in a value":       {strings.Replace(minimal, "Python with", "Python: with", 1), "line 5: the file is not valid YAML ("},
		"no space after the colon": {strings.Replace(minimal, "name: python", "name:python", 1), "line 3: the file is not valid YAML ("},
		"a missing space on the previous line": {
			withSteps("  - packages:\n      - name:jq\n        version: 1.7.1\n"),
			"line 9: the file is not valid YAML (",
		},
		"an unclosed quote": {
			withSteps("  - packages:\n      - name: jq\n        version: \"1.7\n"),
			"line 9: the file is not valid YAML (",
		},
		"an unclosed quote before another quoted value": {
			strings.Replace(withSteps("  - packages:\n      - name: jq\n        version: \"1.7.1\"\n"), `version: "3.12"`, `version: "3.12`, 1),
			"line 8: the file is not valid YAML (",
		},
	} {
		t.Run(name, func(t *testing.T) {
			got := problemsOf(t, tc.source)

			if len(got) != 1 || !strings.HasPrefix(got[0], tc.start) || !strings.HasSuffix(got[0], ")"+hint) {
				t.Errorf("problems = %q, want one that starts with %q and ends with %q", got, tc.start, ")"+hint)
			}
		})
	}
}

// The YAML library repeats a name from the file in some of its messages,
// at any length.
func TestLongMessageOfTheYAMLLibraryIsCut(t *testing.T) {
	got := problemsOf(t, minimal+"steps: *"+strings.Repeat("a", 5000)+"\n")

	if len(got) != 1 || len(got[0]) > 500 || !strings.Contains(got[0], "aaaa ...). The mistake is often in the indentation of a line.") {
		t.Errorf("problems = %q, want one of at most 500 characters in which the message of the library is cut", got)
	}
}

// The YAML library names no line for some mistakes, so the hint names none
// either.
func TestFileThatIsNotYAMLWithoutALineGetsAHintWithoutOne(t *testing.T) {
	wantProblems(t, strings.Replace(minimal, "description: Python with pip and virtual environments", "description: *x", 1),
		`the file is not valid YAML (unknown anchor 'x' referenced). The mistake is often in the indentation of a line. Indent with spaces. Put a space after the colon before an inline value, as in "name: value". Check for missing closing quotes or brackets. Quote values containing ": " or " #", or starting with characters such as "@", "*", ">" or "%"`)
}

func TestRawControlCharacterGetsItsLineAndRemovalAdvice(t *testing.T) {
	wantProblems(t, strings.Replace(minimal, "Python with pip", "Python\x00 with pip", 1),
		"line 5: YAML cannot read the character U+0000. Remove it")
	wantProblems(t, strings.ReplaceAll(minimal+"#\tNote\u0080\n", "\n", "\r\n"),
		"line 6: YAML cannot read the character U+0080. Remove it")
	wantProblems(t, minimal+"#\u007F\n",
		"line 6: YAML cannot read the character U+007F. Remove it")
	wantProblems(t, minimal+"#\uFFFE\n",
		"line 6: YAML cannot read the character U+FFFE. Remove it")
}

func TestYAMLTabAdviceTracksWhatTheParserKnows(t *testing.T) {
	const uncertain = `the file is not valid YAML (found character that cannot start any token). This line begins with a tab. If the tab is indentation, replace it with spaces. Check the following token for an unquoted special character such as "@" or a backtick`
	const nearby = "Check this line and the following lines for a tab used as indentation. Replace it with spaces"
	for _, tc := range []struct{ name, source, want string }{
		{"tab at start of file", "\t" + minimal, "line 1: " + uncertain},
		{"tab alone", minimal + "steps:\n\t- run: make\n", "line 7: " + uncertain},
		{"space before tab", minimal + "steps:\n \t- run: make\n", "line 7: " + uncertain},
		{"tab before a comment", minimal + "\t# note\n", "line 5: the file is not valid YAML (found a tab character that violates indentation). " + nearby},
		{"tab in block indentation", minimal + "steps:\n  - run: |\n\tmake\n", "line 7: the file is not valid YAML (found a tab character where an indentation space is expected). " + nearby},
		{"invalid token after legal tab", minimal + "hosts:\n  build: [a.example.com,\n\t@b]\n", "line 8: " + uncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantProblems(t, tc.source, tc.want)
		})
	}
	mustParse(t, minimal+"hosts:\n  build: [a.example.com,\n\tb.example.com]\n")
}

// YAML accepts more than a reader of the file expects. What would make the
// file mean something else to another program, or make its lines count
// differently in an editor, is refused before anything is read.
func TestFileThatReadsDifferentlyElsewhereIsRejected(t *testing.T) {
	utf16 := []byte{0xff, 0xfe}
	for _, char := range minimal {
		utf16 = append(utf16, byte(char), 0)
	}
	for name, tc := range map[string]struct{ source, want string }{
		"UTF-16":                   {string(utf16), `the file is not text in UTF-8; save it in that encoding`},
		"a byte that is not UTF-8": {minimal + "# caf\xe9\n", `the file is not text in UTF-8; save it in that encoding`},
		"a byte-order mark":        {"\ufeff" + minimal, `the file starts with a byte-order mark, an invisible character; save it as UTF-8 without one`},
		"a lone carriage return": {
			"schema: 1\nkind: module # a comment\rname: other\n" + strings.TrimPrefix(minimal, "schema: 1\nkind: module\n"),
			`line 2: the file has a carriage return (U+000D) on its own. Save the file with LF (Linux) or CRLF (Windows) line endings`,
		},
		"a lone carriage return at the end": {
			minimal + "# end\r",
			`line 6: the file has a carriage return (U+000D) on its own. Save the file with LF (Linux) or CRLF (Windows) line endings`,
		},
		"a line separator": {
			minimal + "# a comment\u2028name: other\n",
			`line 6: the line holds U+2028, which YAML can read as a line break. Use an LF or CRLF line ending if it should start a new line`,
		},
		"a next-line character": {
			minimal + "# a comment\u0085name: other\n",
			`line 6: the line holds U+0085, which YAML can read as a line break. Use an LF or CRLF line ending if it should start a new line`,
		},
		"a directive": {
			"# our module\n%YAML 1.1\n---\n" + minimal,
			`line 2: the line starts with "%", which makes it a YAML directive that changes how the file is read; remove it`,
		},
		"a tag directive": {
			"%TAG ! tag:example.com,2000:\n---\n" + minimal,
			`line 1: the line starts with "%", which makes it a YAML directive that changes how the file is read; remove it`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			wantProblems(t, tc.source, tc.want)
		})
	}
}

func TestByteOrderMarkAfterACommentIsRejected(t *testing.T) {
	wantProblems(t, "# note\n\ufeff# another note\n"+minimal,
		"line 2: the line starts with a byte-order mark. Remove it")
	mustParse(t, "# note\n# another note\n"+minimal)
}

// A file saved on Windows ends its lines with a carriage return and a line
// feed, which every editor counts as one line break.
func TestFileWithWindowsLineEndingsIsRead(t *testing.T) {
	got := mustParse(t, strings.ReplaceAll("---\n"+minimal+"steps:\n  - run: |\n      make\n      make install\n", "\n", "\r\n"))

	if want := []Step{RunStep{Command: "make\nmake install\n"}}; got.Name != "python" || !reflect.DeepEqual(got.Steps, want) {
		t.Errorf("Parse = %+v, want the module python with the steps %+v", *got, want)
	}
}

// An alias repeats a value that stands elsewhere in the file, so the reader
// of a step would not see what it holds. A tag changes what a value is read
// as. Both are refused wherever they stand, also on the name of a field.
func TestYAMLAliasAnchorAndTagAreRejected(t *testing.T) {
	wantProblems(t, strings.Replace(strings.Replace(minimal, "name: python", "name: &n python", 1), "description: Python with pip and virtual environments", "description: *n", 1),
		`line 3: the YAML anchor "&n" names a value so that an alias can repeat it; remove the anchor`,
		`line 5: the YAML alias "*n" stands for a value that is written elsewhere in the file; write the value out here`)
	wantProblems(t, strings.Replace(minimal, "name: python", "name: !!binary cHl0aG9u", 1),
		`line 3: the YAML tag "!!binary" changes what a value is read as; remove the tag`)
	wantProblems(t, strings.Replace(minimal, "name: python", `name: !!int "1"`, 1),
		`line 3: the YAML tag "!!int" changes what a value is read as; remove the tag`)
	wantProblems(t, strings.Replace(minimal, "name: python", `name: !!str python`, 1),
		`line 3: the YAML tag "!!str" changes what a value is read as; remove the tag`)
	wantProblems(t, strings.Replace(minimal, "kind: module", `!custom kind: module`, 1),
		`line 2: the YAML tag "!custom" changes what a value is read as; remove the tag`)
	wantProblems(t, withSteps("  - !!binary run: make install\n"),
		`line 7: the YAML tag "!!binary" changes what a value is read as; remove the tag`)
	// The tag "!" alone, which tells YAML to read the value as text or, in
	// some programs, as whatever it looks like. The third tag of line 7
	// stands behind a letter that takes two bytes.
	wantProblems(t, strings.Replace(minimal, "kind: module", "kind: ! module", 1),
		`line 2: the YAML tag "!" changes what a value is read as; remove the tag`)
	wantProblems(t, strings.Replace(minimal, "kind: module", "! kind: module", 1),
		`line 2: the YAML tag "!" changes what a value is read as; remove the tag`)
	wantProblems(t, minimal+"steps: ! []\nhosts: ! {build: ! [\"\u00fc\", ! a.example.com]}\n",
		`line 6: the YAML tag "!" changes what a value is read as; remove the tag`,
		`line 7: the YAML tag "!" changes what a value is read as; remove the tag`,
		`line 7: the YAML tag "!" changes what a value is read as; remove the tag`,
		`line 7: the YAML tag "!" changes what a value is read as; remove the tag`,
		`line 7: a host under "build" must be a full host name alone, such as api.example.com, but "`+"\u00fc"+`" has no dot; a full host name has at least two parts, such as example.com`)
	wantProblems(t, withSteps("  - !\n    run: make install\n  - ! run: make\n"),
		`line 7: the YAML tag "!" changes what a value is read as; remove the tag`,
		`line 9: the YAML tag "!" changes what a value is read as; remove the tag`)
	wantProblems(t, strings.ReplaceAll(withSteps("  - run: !text\n      echo hello\n"), "\n", "\r\n"),
		`line 7: the YAML tag "!text" changes what a value is read as; remove the tag`)
	wantProblems(t, withSteps("  - run: ! \"echo hello\"\n"),
		`line 7: the YAML tag "!" changes what a value is read as; remove the tag`)
	wantProblems(t, withSteps("  - &first\n    run: make install\n  - *first\n"),
		`line 7: the YAML anchor "&first" names a value so that an alias can repeat it; remove the anchor`,
		`line 9: the YAML alias "*first" stands for a value that is written elsewhere in the file; write the value out here`)
}

// A typing mistake in the name of a field is named once, with the field
// that was meant, and not a second time as a field that is missing.
func TestMistypedFieldIsReportedOnceWithTheFieldThatWasMeant(t *testing.T) {
	wantProblems(t, strings.Replace(minimal, "description:", "descripton:", 1),
		`line 5: unknown field "descripton" in a definition; did you mean "description"? Its fields are schema, kind, name, version, description, steps, services and hosts`)
	wantProblems(t, withSteps("  - download:\n      url: https://example.com/uv\n      sha265: "+checksum+"\n      to: /usr/local/bin/uv\n"),
		`line 9: unknown field "sha265" in a download step; did you mean "sha256"? Its fields are url, sha256, to and mode`)
	wantProblems(t, withSteps("  - npm:\n      package: typescript\n      version: 5.6.2\n      lockfle: package-lock.json\n"),
		`line 10: unknown field "lockfle" in an npm step; did you mean "lockfile"? Its fields are package, version and lockfile`)
	wantProblems(t, withSteps("  - packages:\n      - name: jq\n        versio: 1.7.1\n"),
		`line 9: unknown field "versio" in a package; did you mean "version"? Its fields are name and version`)
	// Two neighbouring letters in the wrong order, also in a short name.
	wantProblems(t, strings.Replace(minimal, "name:", "nmae:", 1),
		`line 3: unknown field "nmae" in a definition; did you mean "name"? Its fields are schema, kind, name, version, description, steps, services and hosts`)
	wantProblems(t, withSteps("  - downlod:\n      url: https://example.com/uv\n"),
		`line 7: unknown step type "downlod"; did you mean "download"? The step types are packages, download, npm, pip, files and run`)
}

// A name that is far from every field, or as near to two of them, gets no
// guess: a wrong guess sends the author the wrong way.
func TestUnknownFieldThatIsNoTypingMistakeGetsNoGuess(t *testing.T) {
	wantProblems(t, withSteps("  - files:\n      - from: files/a\n        to: /etc/a\n        x: 1\n        zz: 2\n        owner: root\n"),
		`line 10: unknown field "x" in a file; its fields are from, to and mode`,
		`line 11: unknown field "zz" in a file; its fields are from, to and mode`,
		`line 12: unknown field "owner" in a file; its fields are from, to and mode`)
	wantProblems(t, withSteps("  - pin: make\n"),
		`line 7: unknown step type "pin"; did you mean "pip"? The step types are packages, download, npm, pip, files and run`)
	wantProblems(t, withSteps("  - rum: make\n  - apt: [jq]\n"),
		`line 7: unknown step type "rum"; did you mean "run"? The step types are packages, download, npm, pip, files and run`,
		`line 8: unknown step type "apt"; the step types are packages, download, npm, pip, files and run`)
}
