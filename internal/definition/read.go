package definition

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"go.yaml.in/yaml/v3"
)

// reader walks the YAML of a definition and collects every problem it
// finds. Its methods read one value each: they report what is wrong with the
// value and return whether it can be used.
//
// The walk is written by hand, over the nodes of the YAML library, instead
// of filling the types of this package through the library. That is how a
// problem gets its line, the name of its field and a message in the words
// of this schema, and how the rules below hold for every value:
//
//   - A field that the schema does not know is a problem, as is a field that
//     is set twice.
//   - A value is used only as the type YAML itself reads it as. YAML reads
//     3.10 as the number 3.1 and 0755 as a number too; where the schema
//     wants text, such a value is a problem, with the quotes that fix it.
//   - The parts of YAML that make a file say something its reader does not
//     see where it stands are problems: an alias (*name) with its anchor
//     (&name), and a tag (!name) that changes what a value is read as.
type reader struct {
	// source holds the lines of the file, and sourceCharacters the
	// characters of the lines that characters was asked for.
	source           []string
	sourceCharacters map[int][]rune
	problems         []Problem
	// tagsAt holds the places, as line and column, at which plainYAML has
	// reported a tag.
	tagsAt map[[2]int]bool
	// explained holds, for the mapping in a node, the fields about which a
	// problem already says what to do: a known field that an unknown field
	// of the mapping was most likely meant to be. required does not report
	// such a field as missing a second time.
	explained map[*yaml.Node][]string
}

func (r *reader) problem(at *yaml.Node, format string, args ...any) {
	r.problems = append(r.problems, Problem{Line: at.Line, Message: fmt.Sprintf(format, args...)})
}

// lineProblem reports a problem with one line of text, the value of what,
// that holds several lines; index counts the lines of the text from 0, and
// wrong says what is wrong with the line. Where the text stands in the file
// line by line, behind a "|", the problem names the line of the file.
func (r *reader) lineProblem(text *yaml.Node, index int, what, wrong string) {
	if text.Style&yaml.LiteralStyle != 0 {
		r.problems = append(r.problems, Problem{Line: text.Line + 1 + index, Message: "this line of " + what + " " + wrong})
		return
	}
	r.problem(text, "line %d of the text of %s %s", index+1, what, wrong)
}

// plainYAML reports every anchor, alias and tag in node and below it. The
// other methods then read the value of a node as if it had none; Parse hands
// out no definition that has a problem.
func (r *reader) plainYAML(node *yaml.Node) {
	switch {
	case node.Kind == yaml.AliasNode:
		r.problem(node, "the YAML alias %s stands for a value that is written elsewhere in the file; write the value out here", quoted("*"+node.Value))
		return // its content is the value elsewhere, which is walked there
	case node.Anchor != "":
		r.problem(node, "the YAML anchor %s names a value so that an alias can repeat it; remove the anchor", quoted("&"+node.Anchor))
	}
	if tag, tagged := r.quotedTag(node); tagged && !r.tagReported(node) {
		if r.tagsAt == nil {
			r.tagsAt = map[[2]int]bool{}
		}
		// A set of fields starts where its first field starts, so the two
		// share a tag that stands there.
		r.tagsAt[[2]int{node.Line, node.Column}] = true
		r.problem(node, "the YAML tag %s changes what a value is read as; remove the tag", tag)
	}
	for _, child := range node.Content {
		r.plainYAML(child)
	}
}

// tagReported includes bare tags, which the YAML node's style omits.
func (r *reader) tagReported(node *yaml.Node) bool {
	return r.tagsAt[[2]int{node.Line, node.Column}]
}

// quotedTag returns a quoted YAML tag or a marker if it could contain
// credentials. The boolean reports whether the node has an explicit tag,
// including a bare "!" that the decoder omits.
func (r *reader) quotedTag(node *yaml.Node) (shown string, hasTag bool) {
	// An untagged block mapping can start at the tag of its first key.
	// Read that key's full decoded tag before reporting this position.
	if node.Kind == yaml.MappingNode && node.Style&yaml.TaggedStyle == 0 && len(node.Content) > 0 {
		key := node.Content[0]
		if key.Line == node.Line && key.Column == node.Column {
			node = key
		}
	}
	tagged := node.Style&yaml.TaggedStyle != 0
	// The full tag can be an address. Check it before cutting the spelling
	// from the source line, which could cut off the credential separators.
	if tagged && couldContainAddressCredentials(node.Tag) {
		return omittedValue, true
	}
	if line := r.characters(node.Line); node.Column >= 1 && node.Column <= len(line) && line[node.Column-1] == '!' {
		// A space or tab separates the tag from its value. Screen the
		// whole token before quoted applies the display limit.
		tag := line[node.Column-1:]
		if end := slices.IndexFunc(tag, func(char rune) bool { return char == ' ' || char == '\t' }); end >= 0 {
			tag = tag[:end]
		}
		return quoted(string(tag)), true
	}
	if tagged {
		return quoted(node.Tag), true
	}
	return "", false
}

// characters returns the characters of a line of the file, counted from 1,
// or none for a line the file does not have. A node says where it starts by
// line and column, and a column counts characters, not bytes. Each line is
// taken apart once, however many nodes stand on it: a file may put all of
// them on one line.
func (r *reader) characters(line int) []rune {
	if line < 1 || line > len(r.source) {
		return nil
	}
	if r.sourceCharacters == nil {
		r.sourceCharacters = map[int][]rune{}
	}
	characters, taken := r.sourceCharacters[line]
	if !taken {
		characters = []rune(r.source[line-1])
		r.sourceCharacters[line] = characters
	}
	return characters
}

// fields reads node, the value of what, as a mapping whose keys are among
// known, and returns the values by key. what names the place in the words of
// a message, such as `a download step`; the message for a value that is no
// mapping starts with it.
func (r *reader) fields(node *yaml.Node, what string, known ...string) (map[string]*yaml.Node, bool) {
	return r.fieldsWithHints(node, what, fieldHints{}, known...)
}

type fieldHints struct {
	unknown  func(string) string
	repeated string
}

func (r *reader) listEntryFields(node *yaml.Node, what string, known ...string) (map[string]*yaml.Node, bool) {
	const hint = `. If this field starts another entry, put "- " in front of it and line up the dashes`
	return r.fieldsWithHints(node, what, fieldHints{repeated: hint}, known...)
}

func (r *reader) fieldsWithHints(node *yaml.Node, what string, hints fieldHints, known ...string) (map[string]*yaml.Node, bool) {
	if r.reportMissingColonSpace(node, known) {
		return nil, false
	}
	if !r.kind(node, what, yaml.MappingNode, `a set of fields, each written as "field: value" (the fields `+enumerate(known)+`)`) {
		return nil, false
	}
	fields := map[string]*yaml.Node{}
	firstLine := map[string]int{}
	// The content of a mapping is its keys and values in turn.
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, value := node.Content[i], node.Content[i+1]
		name := key.Value
		switch line, seen := firstLine[name]; {
		case key.Kind != yaml.ScalarNode:
			// YAML allows a list, a mapping or an alias in place of a name.
			r.problem(key, "the name of a field in %s must be one word; its fields are %s", what, enumerate(known))
		case !slices.Contains(known, name):
			if hints.unknown != nil {
				if advice := hints.unknown(name); advice != "" {
					r.problem(key, "unknown field %s in %s. %s", quoted(name), what, advice)
					continue
				}
			}
			if meant, found := closest(name, known); found {
				r.problem(key, "unknown field %s in %s; did you mean %q? Its fields are %s", quoted(name), what, meant, enumerate(known))
				r.noteExplained(node, meant)
			} else {
				r.problem(key, "unknown field %s in %s; its fields are %s", quoted(name), what, enumerate(known))
			}
		case seen:
			r.problem(key, "field %q is set a second time; it is already set on line %d%s", name, line, hints.repeated)
			hints.repeated = "" // one hint per entry
		default:
			firstLine[name] = key.Line
			fields[name] = value
		}
	}
	return fields, true
}

// reportMissingColonSpace recognises a known field written without the
// space that would make YAML read the scalar as a mapping.
func (r *reader) reportMissingColonSpace(node *yaml.Node, known []string) bool {
	if node.Kind != yaml.ScalarNode || node.Style != 0 || node.Anchor != "" || r.tagReported(node) {
		return false
	}
	name, value, found := strings.Cut(node.Value, ":")
	if !found || value == "" || strings.TrimLeft(value, " \t\r\n") != value || !slices.Contains(known, name) {
		return false
	}
	r.problem(node, "YAML reads this as a single value. Put a space after %q", name+":")
	return true
}

func (r *reader) noteExplained(mapping *yaml.Node, field string) {
	if r.explained == nil {
		r.explained = map[*yaml.Node][]string{}
	}
	r.explained[mapping] = append(r.explained[mapping], field)
}

// missing reports whether the mapping in node lacks the field name and
// nothing was said about that yet: fields holds no such field, and no
// problem of the mapping explains what to do about it.
func (r *reader) missing(node *yaml.Node, fields map[string]*yaml.Node, name string) bool {
	_, set := fields[name]
	return !set && !slices.Contains(r.explained[node], name)
}

// required reports every field of names that fields, the fields of what
// read from the mapping in node, does not hold. The problem stands on the
// line of at: the line on which what begins.
func (r *reader) required(at, node *yaml.Node, fields map[string]*yaml.Node, what string, names ...string) {
	for _, name := range names {
		if r.missing(node, fields, name) {
			r.problem(at, "%s needs the field %q", what, name)
		}
	}
}

// optional returns a supplied value and reports a field written with no value.
func (r *reader) optional(fields map[string]*yaml.Node, name string) (*yaml.Node, bool) {
	value, set := fields[name]
	if set && isNull(value) {
		r.problem(value, "%s has no value. Give it a value or leave it out", field(name))
		return nil, false
	}
	return value, set
}

// closest returns the name among known that written is most likely a typing
// mistake for: the one name that is at most two edits away, or one edit for
// a name of up to four characters, of which two edits would leave little.
// Two neighbouring characters in the wrong order count as one edit.
func closest(written string, known []string) (string, bool) {
	var candidates []string
	for _, name := range known {
		allowed := 2
		if min(len(written), len(name)) <= 4 {
			allowed = 1
		}
		if editDistance(written, name) <= allowed {
			candidates = append(candidates, name)
		}
	}
	if len(candidates) != 1 {
		return "", false
	}
	return candidates[0], true
}

// editDistance is the number of edits that turn a into b: a character
// inserted, deleted or replaced, or two neighbouring characters swapped. It
// is counted as far as longestName on each side: a name from the file can
// be as long as the file.
func editDistance(a, b string) int {
	const longestName = 32
	x, y := []rune(a), []rune(b)
	if len(x) > longestName || len(y) > longestName {
		return longestName
	}
	// distance[i][j] is the distance between the first i characters of a
	// and the first j characters of b.
	distance := make([][]int, len(x)+1)
	for i := range distance {
		distance[i] = make([]int, len(y)+1)
		distance[i][0] = i
	}
	for j := range distance[0] {
		distance[0][j] = j
	}
	for i := 1; i <= len(x); i++ {
		for j := 1; j <= len(y); j++ {
			replace := distance[i-1][j-1]
			if x[i-1] != y[j-1] {
				replace++
			}
			distance[i][j] = min(replace, distance[i-1][j]+1, distance[i][j-1]+1)
			if i > 1 && j > 1 && x[i-1] == y[j-2] && x[i-2] == y[j-1] {
				distance[i][j] = min(distance[i][j], distance[i-2][j-2]+1)
			}
		}
	}
	return distance[len(x)][len(y)]
}

// list reads node, the value of what, as a list and returns its entries.
func (r *reader) list(node *yaml.Node, what string) ([]*yaml.Node, bool) {
	if !r.kind(node, what, yaml.SequenceNode, `a list, each entry on a line of its own that starts with "- "`) {
		return nil, false
	}
	return node.Content, true
}

// filledList reads node, the value of what, as a list that has at least one
// entry; entry names what an entry is, for the message.
func (r *reader) filledList(node *yaml.Node, what, entry string) []*yaml.Node {
	entries, ok := r.list(node, what)
	if ok && len(entries) == 0 {
		r.problem(node, "%s needs at least one %s", what, entry)
	}
	return entries
}

// kind reports whether node, the value of what, is of the kind want, and
// reports a problem when it is not. expected describes the kind for the
// message.
func (r *reader) kind(node *yaml.Node, what string, want yaml.Kind, expected string) bool {
	switch {
	case node.Kind == yaml.AliasNode:
		// plainYAML has reported it.
	case isNull(node):
		r.problem(node, "%s has no value. Give it a value", what)
	case node.Kind == want:
		return true
	default:
		r.problem(node, "%s must be %s, not %s", what, expected, kindName(node.Kind))
	}
	return false
}

// textRule says which text a field may hold beyond the rules for all text.
type textRule struct {
	// lines allows the text to hold line breaks, as the commands of a run
	// step do. lineLimit is then the largest number of characters of one
	// line, and no line ends with a space.
	lines     bool
	lineLimit int
	// limit is the largest number of characters, or 0 for no limit.
	limit int
	// singleSpaces refuses two spaces in a row and a space at either end,
	// in text that a preview shows on a row among others.
	singleSpaces bool
}

// text reads node, the value of what, as text: a value that YAML itself
// reads as text, that is not empty and that holds no character a reader
// cannot see.
func (r *reader) text(node *yaml.Node, what string, rule textRule) (string, bool) {
	if !r.kind(node, what, yaml.ScalarNode, "text") {
		return "", false
	}
	if !r.readAsText(node, what) {
		return "", false
	}
	value := node.Value
	if value == "" {
		r.problem(node, "%s is empty. Give it a value", what)
		return "", false
	}
	if rule.lines {
		return value, r.textLines(node, what, rule)
	}
	if strings.Contains(value, "\n") || node.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		// With ">" or "|" in front, a value keeps its line breaks or has
		// them joined; either way the file shows several lines for one.
		r.problem(node, `%s must be one line; write the value on one line, without ">" or "|" in front`, what)
		return "", false
	}
	if wrong := wrongCharacter(value); wrong != "" {
		r.problem(node, "%s %s", what, wrong)
		return "", false
	}
	if rule.singleSpaces {
		if advice := spacingAdvice(value); advice != "" {
			r.problem(node, "%s must hold single spaces between its words and none at its start or end. %s", what, advice)
			return "", false
		}
	}
	if rule.limit > 0 && len([]rune(value)) > rule.limit {
		r.problem(node, "%s is %d characters long; the limit is %d", what, len([]rune(value)), rule.limit)
		return "", false
	}
	return value, true
}

// spacingAdvice returns "" for correct spacing. Otherwise it shows the
// value to check or names every repair when the value must be hidden.
func spacingAdvice(value string) string {
	leading := strings.HasPrefix(value, " ")
	trailing := strings.HasSuffix(value, " ")
	repeated := strings.Contains(strings.Trim(value, " "), "  ")
	if !leading && !trailing && !repeated {
		return ""
	}
	if shown, hidden := quotedValue(value); !hidden {
		return "Check " + shown
	}
	var advice []string
	switch {
	case leading && trailing:
		advice = append(advice, "Remove spaces from both ends of the value")
	case leading:
		advice = append(advice, "Remove spaces from the start of the value")
	case trailing:
		advice = append(advice, "Remove spaces from the end of the value")
	}
	if repeated {
		advice = append(advice, "Replace consecutive spaces with a single space")
	}
	return strings.Join(advice, ". ")
}

// readAsText reports whether YAML itself reads the single value in node,
// the value of what, as text. If YAML reads it as something else, that is a
// problem, which readAsText reports unless the value carries a tag, which
// plainYAML has reported. So is a value without quotes that this package
// reads as text and other programs do not.
func (r *reader) readAsText(node *yaml.Node, what string) bool {
	tag, alternative := textTag(node)
	if tag == "!!str" {
		return true
	}
	if node.Style&yaml.TaggedStyle != 0 {
		return false
	}
	source := "YAML interprets"
	if alternative {
		source = "Some YAML readers interpret"
	}
	advice := "Write the value in quotes"
	if len(node.Value) <= longestValueShown {
		advice = fmt.Sprintf("Write %q with the quotes", node.Value)
	}
	r.problem(node, "%s must be text. %s this unquoted value as %s. %s", what, source, tagName(tag), advice)
	return false
}

// textTag reports the decoder's tag or a tag another YAML reader could use
// for an unquoted value the decoder reads as text.
func textTag(node *yaml.Node) (tag string, alternative bool) {
	tag = node.ShortTag()
	if tag == "!!str" && node.Style == 0 {
		switch {
		case olderBoolean.MatchString(node.Value):
			return "!!bool", true
		case yamlNumber.MatchString(node.Value):
			return "!!float", true
		}
	}
	return tag, false
}

var (
	// YAML 1.1 also resolves these words as booleans.
	olderBoolean = regexp.MustCompile(`^(?i:y|yes|n|no|on|off)$`)

	// Recognize YAML 1.1 and YAML 1.2 Core number forms without converting
	// them to a machine number. Keep the signs, separators and prefixes
	// that go-yaml accepts even when the value overflows its numeric types.
	yamlNumber = regexp.MustCompile(`^(?:[-+]?(?:` +
		`(?:[0-9][0-9_]*(?:\.[0-9_]*)?|\.[0-9_]*[0-9][0-9_]*)(?:[eE][-+]?[0-9_]*[0-9][0-9_]*)?|` +
		`[0-9][0-9_]*(?::[0-5]?[0-9])+(?:\.[0-9_]*)?|` +
		`0(?:[bB][01_]*[01][01_]*|[oO][0-7_]*[0-7][0-7_]*|[xX][0-9a-fA-F_]*[0-9a-fA-F][0-9a-fA-F_]*)|` +
		`\.(?:inf|Inf|INF))|\.(?:nan|NaN|NAN))$`)
)

// textLines checks text that may hold several lines, the commands of a run
// step, line by line, and reports whether every line obeys rule.
func (r *reader) textLines(node *yaml.Node, what string, rule textRule) bool {
	before := len(r.problems)
	for index, line := range strings.Split(node.Value, "\n") {
		switch wrong := wrongCharacter(line); {
		case wrong != "":
			r.lineProblem(node, index, what, wrong)
		case len([]rune(line)) > rule.lineLimit:
			r.lineProblem(node, index, what, fmt.Sprintf(`is %d characters long; the limit is %d. End a line with "\" to continue a command on the next line`, len([]rune(line)), rule.lineLimit))
		case strings.HasSuffix(line, " "):
			// Behind a "\", a space that nobody sees stops the command from
			// going on in the next line.
			r.lineProblem(node, index, what, "ends with a space, which cannot be seen there; remove it")
		}
	}
	return len(r.problems) == before
}

// wrongCharacter says what is wrong with the first character of line, one
// line of text, that fails the character checks. A line that passes gives "".
func wrongCharacter(line string) string {
	for _, char := range line {
		switch {
		case char == '\n':
			// Not a character of a line; text tells whether it may stand.
		case char == '\t':
			return "holds a tab, which looks like spaces but is another character; write spaces instead"
		case !visible(char):
			return fmt.Sprintf("holds the character U+%04X, which falls outside the printable text rules for a definition. Remove it", char)
		}
	}
	return ""
}

// visible reports whether char passes the printable-text checks. The reader
// also rejects certain printable characters that can appear blank or affect
// nearby characters.
func visible(char rune) bool {
	switch {
	case !strconv.IsPrint(char):
		// Includes control characters, invisible formatting characters,
		// non-ASCII spaces, and unassigned or private-use code points.
		return false
	case unicode.Is(unicode.Other_Default_Ignorable_Code_Point, char), unicode.Is(unicode.Variation_Selector, char):
		// Such as the Hangul filler U+3164, which counts as a letter.
		return false
	case char == '\u2800':
		// The Braille pattern without dots, which counts as a symbol.
		return false
	}
	return true
}

// textForm checks a field's spelling. On failure it returns a rule that
// completes the sentence "the field must ...".
type textForm func(value string) string

func patternForm(pattern, rule string) textForm {
	matches := regexp.MustCompile(pattern).MatchString
	return func(value string) string {
		if !matches(value) {
			return rule
		}
		return ""
	}
}

// matching reads node, the value of what, as text of the given form.
func (r *reader) matching(node *yaml.Node, what string, form textForm) string {
	return r.textWithForm(node, what, func(value string) string {
		if rule := form(value); rule != "" {
			r.problem(node, "%s must %s; it is %s", what, rule, quoted(value))
			return ""
		}
		return value
	})
}

// textWithForm applies check to a text value and returns its checked form.
// The check reports any problem and returns an empty string on failure.
// For a scalar YAML reads as another type, check the form first so the
// reader only suggests quotes when they would make the value valid.
func (r *reader) textWithForm(node *yaml.Node, what string, check func(string) string) string {
	if checkFormBeforeText(node) {
		value := check(node.Value)
		if value != "" && r.readAsText(node, what) {
			return value
		}
		return ""
	}
	value, ok := r.text(node, what, textRule{})
	if !ok {
		return ""
	}
	return check(value)
}

// checkFormBeforeText reports whether a scalar has a YAML interpretation
// other than text or null and the decoder did not record an explicit tag.
func checkFormBeforeText(node *yaml.Node) bool {
	if node.Kind != yaml.ScalarNode || node.Style&yaml.TaggedStyle != 0 {
		return false
	}
	tag, _ := textTag(node)
	return tag != "!!str" && tag != "!!null"
}

// field names a field for a message, as the what of the methods above.
func field(name string) string {
	return "field " + strconv.Quote(name)
}

func isNull(node *yaml.Node) bool {
	return node.Kind == yaml.ScalarNode && node.ShortTag() == "!!null"
}

// kindName names the kind of a YAML value for a message.
func kindName(kind yaml.Kind) string {
	switch kind {
	case yaml.SequenceNode:
		return "a list"
	case yaml.MappingNode:
		return "a set of fields"
	}
	return "a single value"
}

// tagName names what YAML reads a single value as, for a message.
func tagName(tag string) string {
	switch tag {
	case "!!int", "!!float":
		return "a number"
	case "!!bool":
		return "a boolean"
	case "!!timestamp":
		return "a date"
	}
	return "something other than text"
}

// enumerate writes names as a list in a sentence: "a, b and c".
func enumerate(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	last := len(names) - 1
	return strings.Join(names[:last], ", ") + " and " + names[last]
}
