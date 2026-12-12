// Package definition reads definitions: the declarative descriptions of the
// components that can be installed into a sandbox. A component is a module,
// an agent or a tool. CONTEXT.md at the root of the repository defines these
// words and the others this package uses, such as helper, gateway, build
// container and allow-list.
//
// A definition is one YAML document in a versioned schema; docs/definitions.md
// describes the schema for the people who write definitions. Parse reads a
// document strictly: it either returns a Definition whose every value obeys
// the schema or an InvalidError with the problems it reports and any line
// numbers it could identify.
//
// The package says what a definition holds. It does not say how a preview
// shows a definition or which JSON a command prints for one: that belongs
// to the command, in internal/cli.
package definition

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// schemaVersion is the version of the schema that this package reads.
const schemaVersion = 1

// MaxSize is the largest definition, in bytes, that Parse reads: 1 MiB,
// which maxSizeWords names in a message.
const (
	MaxSize      = 1 << 20
	maxSizeWords = "1 MiB"
)

// Kind says which kind of component a definition describes.
type Kind string

// The kinds of component.
const (
	KindModule Kind = "module"
	KindAgent  Kind = "agent"
	KindTool   Kind = "tool"
)

// Definition is the description of one component, as Parse read it.
type Definition struct {
	// Schema is the version of the schema the definition is written in.
	Schema int
	Kind   Kind
	// Name identifies the component among those of its kind.
	Name string
	// Version is the version of the definition.
	Version string
	// Description says in one line what the component is.
	Description string
	// Steps install the component. They run in this order.
	Steps []Step
	// Services run in the agent container for as long as the component is
	// installed.
	Services []Service

	// The hosts listed under "hosts", in lower case. They are not all the
	// hosts a build needs, so they are not exported: BuildHosts and
	// RuntimeHosts are the one way to ask what may be reached.
	listedBuildHosts   []string
	listedRuntimeHosts []string
}

// RequiredFiles lists the relative paths that typed steps read from the
// definition folder, sorted by name and with each path listed once.
func (d *Definition) RequiredFiles() []string {
	var paths []string
	for _, step := range d.Steps {
		paths = append(paths, step.RequiredFiles()...)
	}
	return sortedOnce(paths)
}

// Clone makes an independent copy of a definition returned by Parse.
func (d *Definition) Clone() *Definition {
	if d == nil {
		return nil
	}
	clone := *d
	clone.listedBuildHosts = slices.Clone(d.listedBuildHosts)
	clone.listedRuntimeHosts = slices.Clone(d.listedRuntimeHosts)
	if d.Steps != nil {
		clone.Steps = make([]Step, len(d.Steps))
		for i, step := range d.Steps {
			clone.Steps[i] = step.Clone()
		}
	}
	clone.Services = slices.Clone(d.Services)
	for i, service := range clone.Services {
		clone.Services[i].Command = slices.Clone(service.Command)
	}
	return &clone
}

// Parse reads the definition in data, the content of a YAML file. For a file
// that is not a valid definition it returns an *InvalidError.
func Parse(data []byte) (*Definition, error) {
	root, lines, problem := document(data)
	if problem != nil {
		return nil, &InvalidError{Problems: []Problem{*problem}}
	}
	r := &reader{source: lines}
	r.plainYAML(root)
	definition := r.definition(root)
	if len(r.problems) > 0 {
		slices.SortStableFunc(r.problems, func(a, b Problem) int { return a.Line - b.Line })
		return nil, &InvalidError{Problems: r.problems}
	}
	return definition, nil
}

// document returns the one YAML document that data holds, with the lines
// of the file, or the problem with the file as a whole.
//
// document checks UTF-8 encoding, byte-order marks, line endings and
// directives before the YAML library reads the file. Restricting the
// line endings to LF and CRLF keeps line numbers consistent across
// editors that recognize those forms.
func document(data []byte) (*yaml.Node, []string, *Problem) {
	switch {
	case len(data) > MaxSize:
		return nil, nil, &Problem{Message: "the file is larger than " + maxSizeWords + ", the limit for a definition"}
	case !utf8.Valid(data):
		return nil, nil, &Problem{Message: "the file is not text in UTF-8; save it in that encoding"}
	case bytes.HasPrefix(data, []byte("\uFEFF")):
		return nil, nil, &Problem{Message: "the file starts with a byte-order mark, an invisible character; save it as UTF-8 without one"}
	}
	lines := strings.Split(string(data), "\n")
	directives := true // no content yet: a line that starts with % is a directive
	for number, line := range lines {
		if number < len(lines)-1 {
			line = strings.TrimSuffix(line, "\r") // CR followed by LF
			lines[number] = line
		}
		if at := strings.IndexAny(line, "\r\u0085\u2028\u2029"); at >= 0 {
			char, _ := utf8.DecodeRuneInString(line[at:])
			if char == '\r' {
				return nil, nil, &Problem{Line: number + 1, Message: "the file has a carriage return (U+000D) on its own. Save the file with LF (Linux) or CRLF (Windows) line endings"}
			}
			return nil, nil, &Problem{Line: number + 1, Message: fmt.Sprintf("the line holds U+%04X, which YAML can read as a line break. Use an LF or CRLF line ending if it should start a new line", char)}
		}
		switch content := strings.TrimLeft(line, " "); {
		case strings.HasPrefix(line, "\uFEFF"):
			return nil, nil, &Problem{Line: number + 1, Message: "the line starts with a byte-order mark. Remove it"}
		case directives && strings.HasPrefix(line, "%"):
			return nil, nil, &Problem{Line: number + 1, Message: `the line starts with "%", which makes it a YAML directive that changes how the file is read; remove it`}
		case content != "" && !strings.HasPrefix(content, "#"):
			directives = false
		}
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var first, second yaml.Node
	switch err := decoder.Decode(&first); {
	case errors.Is(err, io.EOF):
		return nil, nil, &Problem{Message: "the file is empty"}
	case err != nil:
		return nil, nil, notYAML(err, lines)
	}
	switch err := decoder.Decode(&second); {
	case err == nil:
		return nil, nil, &Problem{Line: second.Line, Message: `the file holds a second YAML document after "---"; a file holds one definition`}
	case !errors.Is(err, io.EOF):
		return nil, nil, notYAML(err, lines)
	}
	// A document node holds the one value of the document. A file with
	// nothing but "---" holds a document without a value.
	if len(first.Content) != 1 || isNull(first.Content[0]) {
		return nil, nil, &Problem{Message: "the file is empty"}
	}
	return first.Content[0], lines, nil
}

// The hint that follows the message of the YAML library, which names what
// its parser expected and not what the author did. The library does not
// name a line for every mistake.
const (
	yamlHintForLine = "Check this line, the line before it and the next few lines for indentation mistakes. " +
		"If a quote is unclosed, its opening quote can be several lines earlier. " + yamlHint
	yamlHintForFile = "The mistake is often in the indentation of a line. " + yamlHint
	yamlHint        = `Indent with spaces. Put a space after the colon before an inline value, as in "name: value". ` +
		`Check for missing closing quotes or brackets. ` +
		`Quote values containing ": " or " #", or starting with characters such as "@", "*", ">" or "%"`
)

// notYAML words an error of the YAML library, which starts with "yaml: "
// and, where the library knows it, the line.
func notYAML(err error, lines []string) *Problem {
	message, hint := strings.TrimPrefix(err.Error(), "yaml: "), yamlHintForFile
	problem := &Problem{}
	if parts := libraryLine.FindStringSubmatch(message); parts != nil {
		// The number has at most 7 digits: a file has at most MaxSize lines.
		problem.Line, _ = strconv.Atoi(parts[1])
		message, hint = parts[2], yamlHintForLine
	}
	switch message {
	case "control characters are not allowed":
		if location := disallowedYAMLCharacter(lines); location != nil {
			return location
		}
		hint = "Remove the disallowed character from the file"
	case "found a tab character that violates indentation",
		"found a tab character where an indentation space is expected":
		// The scanner can report the start of the value rather than the
		// line with the tab. It omits a location on the first line.
		problem.Line = max(1, problem.Line)
		hint = "Check this line and the following lines for a tab used as indentation. Replace it with spaces"
	case "found character that cannot start any token":
		// In flow collections the parser can skip a leading tab and
		// report this same error for the token that follows it.
		line := max(1, problem.Line)
		if line <= len(lines) && strings.HasPrefix(strings.TrimLeft(lines[line-1], " "), "\t") {
			problem.Line = line
			hint = `This line begins with a tab. If the tab is indentation, replace it with spaces. Check the following token for an unquoted special character such as "@" or a backtick`
		}
	}
	// The library repeats a name from the file in some messages, at any
	// length.
	if characters := []rune(message); len(characters) > longestLibraryMessage {
		message = string(characters[:longestLibraryMessage]) + " ..."
	}
	problem.Message = "the file is not valid YAML (" + message + "). " + hint
	return problem
}

// disallowedYAMLCharacter locates a character the YAML reader rejected.
// The reader supplies no position for this error. The lines here have
// already been checked for encoding and line endings.
func disallowedYAMLCharacter(lines []string) *Problem {
	for i, line := range lines {
		for _, char := range line {
			if (unicode.IsControl(char) && char != '\t') || char == '\uFFFE' || char == '\uFFFF' {
				return &Problem{Line: i + 1, Message: fmt.Sprintf("YAML cannot read the character U+%04X. Remove it", char)}
			}
		}
	}
	return nil
}

// longestLibraryMessage is how many characters of a message of the YAML
// library a problem shows.
const longestLibraryMessage = 120

var libraryLine = regexp.MustCompile(`^line ([0-9]{1,7}): (.*)$`)

// definition reads the top level of a definition.
func (r *reader) definition(node *yaml.Node) *Definition {
	fields, ok := r.fieldsWithHints(node, "a definition", fieldHints{unknown: definitionFieldHint}, "schema", "kind", "name", "version", "description", "steps", "services", "hosts")
	if !ok {
		return nil
	}
	if !r.schema(node, fields) {
		return nil
	}
	definition := &Definition{Schema: schemaVersion}
	r.required(node, node, fields, "a definition", "kind", "name", "version", "description")
	if value, set := fields["kind"]; set {
		definition.Kind = Kind(r.matching(value, field("kind"), componentKind))
	}
	if value, set := fields["name"]; set {
		definition.Name = r.matching(value, field("name"), identifier)
	}
	if value, set := fields["version"]; set {
		definition.Version = r.matching(value, field("version"), definitionVersion)
	}
	if value, set := fields["description"]; set {
		definition.Description, _ = r.text(value, field("description"), textRule{limit: longestDescription, singleSpaces: true})
	}
	if value, set := r.optional(fields, "steps"); set {
		definition.Steps = r.steps(value)
	}
	if value, set := r.optional(fields, "services"); set {
		definition.Services = r.services(value)
	}
	if value, set := r.optional(fields, "hosts"); set {
		definition.listedBuildHosts, definition.listedRuntimeHosts = r.hosts(value)
	}
	return definition
}

// definitionFieldHint names the likely destination of an outdented field.
func definitionFieldHint(name string) string {
	switch {
	case slices.Contains(hostFields, name):
		return `Indent it under "hosts"`
	case slices.Contains(serviceFields, name):
		return `Indent it within its entry under "services"`
	}
	var types []string
	for _, kind := range stepTypes {
		if slices.Contains(kind.fields, name) {
			types = append(types, kind.name)
		}
	}
	if len(types) == 0 {
		return ""
	}
	return fmt.Sprintf("Steps of type %s accept this field. Indent it within the step", strings.Join(types, " or "))
}

// longestDescription is the largest number of characters of a description.
const longestDescription = 200

// schema reports whether the "schema" field among fields, the fields of the
// definition in node, names the version of the schema that this package
// reads. If it does not, that is the one problem of the definition: a
// definition in another schema may mean something else by the same fields,
// so nothing else in it is judged.
func (r *reader) schema(node *yaml.Node, fields map[string]*yaml.Node) bool {
	value := fields["schema"]
	if value != nil {
		if tag, tagged := r.quotedTag(value); tagged {
			r.problems = nil
			r.problem(value, `field "schema" has the YAML tag %s. Remove the tag from the schema version`, tag)
			return false
		}
	}
	version, isVersion := versionIn(value)
	if isVersion && version == schemaVersion {
		return true
	}
	r.problems = nil
	purpose := fmt.Sprintf(`a definition names the version of the schema it is written in, and this prompt-jail reads schema %d: write "schema: %d"`, schemaVersion, schemaVersion)
	switch {
	case value == nil:
		// The field may be there under a mistyped name.
		for i := 0; i+1 < len(node.Content); i += 2 {
			if key := node.Content[i]; key.Kind == yaml.ScalarNode && key.Value != "schema" && editDistance(key.Value, "schema") <= 2 {
				r.problem(key, `unknown field %s; did you mean "schema"? Every other problem of the file is left out until this is put right: %s`, quoted(key.Value), purpose)
				return false
			}
		}
		r.problem(node, `the field "schema" is missing, and every other problem of the file is left out until it is there: %s`, purpose)
	case isVersion:
		// Higher: 1 is the lowest version, so no lower one exists.
		r.problem(value, "schema %d is newer than this prompt-jail, which reads schema %d; update prompt-jail to use this definition", version, schemaVersion)
	case value.Kind == yaml.ScalarNode && value.ShortTag() == "!!str" && value.Value == strconv.Itoa(schemaVersion):
		r.problem(value, `field "schema" must be a number, but in quotes it is text; write it without quotes: schema: %d`, schemaVersion)
	default:
		r.problem(value, `field "schema" must be a whole number such as 1, without sign, quotes or leading zeros; %s`, purpose)
	}
	return false
}

// versionIn returns the schema version that value holds and reports whether
// it holds one: a whole number from 1 in its plainest form, so that "01"
// and "+1" are no versions.
func versionIn(value *yaml.Node) (int, bool) {
	if value == nil || value.Kind != yaml.ScalarNode || value.Style != 0 || !plainNumber.MatchString(value.Value) {
		return 0, false
	}
	version, err := strconv.Atoi(value.Value)
	return version, err == nil
}

var plainNumber = regexp.MustCompile(`^[1-9][0-9]{0,8}$`)

// The forms of kinds, names and versions.
var (
	componentKind = patternForm(
		"^("+string(KindModule)+"|"+string(KindAgent)+"|"+string(KindTool)+")$",
		`be "module", "agent" or "tool"`,
	)
	identifier = patternForm(
		`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`,
		"be 1 to 63 lower-case letters from a to z, digits and hyphens, and must not start or end with a hyphen",
	)
	definitionVersion = patternForm(
		`^[A-Za-z0-9][A-Za-z0-9._+~-]{0,63}$`,
		"start with a letter or digit and hold at most 64 characters drawn from ASCII letters, digits and . _ + ~ -",
	)
)
