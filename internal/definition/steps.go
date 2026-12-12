package definition

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Step is one step of a definition: one thing that is done to install the
// component. The steps of a definition run in the order they are written.
//
// Every step but one is typed: its type says what it does, and its fields
// say to what. The exception is RunStep, the free-form step.
type Step interface {
	// Type returns the type of the step as a definition writes it, such as
	// "download".
	Type() string
	// FreeForm reports whether the step runs commands as they are written,
	// so that its fields cannot say what it installs or changes. A preview
	// highlights such a step.
	FreeForm() bool
	// Clone returns an independent copy of the step.
	Clone() Step
	// RequiredFiles lists the paths this step reads from the definition folder.
	RequiredFiles() []string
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

// PackagesStep installs packages of the distribution, each in one exact
// version.
type PackagesStep struct {
	Packages []Package
}

// Package is one package of the distribution in the version to install.
type Package struct {
	Name    string
	Version string
}

// DownloadStep downloads one file and checks it against its checksum.
type DownloadStep struct {
	// URL is the https address of the file.
	URL string
	// SHA256 is the SHA-256 checksum the file must have, as 64 characters
	// from 0-9 and a-f.
	SHA256 string
	// To is the absolute path at which the file is placed.
	To string
	// Mode holds the permissions of the placed file as four octal digits,
	// such as "0644". Only the owner can have the right to write.
	Mode string
}

// NpmStep installs one npm package in one exact version, with the versions
// of everything it depends on taken from a lockfile.
type NpmStep struct {
	Package string
	Version string
	// Lockfile is the path of the lockfile in the folder of the definition.
	Lockfile string
}

// PipStep installs one Python package in one exact version, with the
// versions of everything it depends on taken from a lockfile.
type PipStep struct {
	Package string
	Version string
	// Lockfile is the path of the lockfile in the folder of the definition.
	Lockfile string
}

// FilesStep places files that come with the definition.
type FilesStep struct {
	Files []File
}

// File is one file to place.
type File struct {
	// From is the path of the file in the folder of the definition.
	From string
	// To is the absolute path at which the file is placed.
	To string
	// Mode holds the permissions of the placed file as four octal digits,
	// such as "0644".
	Mode string
}

// Host returns the host that the address of the download names, in lower
// case, and reports whether the address names one: it does for every step
// that Parse read.
func (s DownloadStep) Host() (string, bool) {
	host, wrong := downloadHost(s.URL)
	return host, wrong == ""
}

// RunStep is the free-form step, the escape hatch for an installer that no
// typed step covers: it runs commands as they are written.
type RunStep struct {
	// Command holds the commands, one or more lines of shell, each of at
	// most longestCommandLine characters, subject to the same character
	// checks as other text values.
	Command string
}

// longestCommandLine is the largest number of characters of one line of
// the commands of a run step.
const longestCommandLine = 200

// The types of step, as a definition writes them.
const (
	typePackages = "packages"
	typeDownload = "download"
	typeNpm      = "npm"
	typePip      = "pip"
	typeFiles    = "files"
	typeRun      = "run"
)

func (PackagesStep) Type() string { return typePackages }
func (DownloadStep) Type() string { return typeDownload }
func (NpmStep) Type() string      { return typeNpm }
func (PipStep) Type() string      { return typePip }
func (FilesStep) Type() string    { return typeFiles }
func (RunStep) Type() string      { return typeRun }

func (PackagesStep) FreeForm() bool { return false }
func (DownloadStep) FreeForm() bool { return false }
func (NpmStep) FreeForm() bool      { return false }
func (PipStep) FreeForm() bool      { return false }
func (FilesStep) FreeForm() bool    { return false }
func (RunStep) FreeForm() bool      { return true }

func (s PackagesStep) Clone() Step {
	s.Packages = slices.Clone(s.Packages)
	return s
}

func (s FilesStep) Clone() Step {
	s.Files = slices.Clone(s.Files)
	return s
}

func (s DownloadStep) Clone() Step { return s }
func (s NpmStep) Clone() Step      { return s }
func (s PipStep) Clone() Step      { return s }
func (s RunStep) Clone() Step      { return s }

func (PackagesStep) RequiredFiles() []string { return nil }
func (DownloadStep) RequiredFiles() []string { return nil }
func (RunStep) RequiredFiles() []string      { return nil }
func (s NpmStep) RequiredFiles() []string    { return []string{s.Lockfile} }
func (s PipStep) RequiredFiles() []string    { return []string{s.Lockfile} }

func (s FilesStep) RequiredFiles() []string {
	paths := make([]string, len(s.Files))
	for i, file := range s.Files {
		paths[i] = file.From
	}
	return paths
}

// defaultMode is the mode of a placed file whose step names none: the owner
// may write the file, everyone may read it, nobody may run it.
const defaultMode = "0644"

// stepTypes are the types of step, in the order the documentation lists
// them, with the function that reads the value of each. Such a function
// returns the step as far as it could read it; Parse hands out no step of a
// definition that has a problem.
var stepTypes = []stepType{
	{typePackages, yaml.SequenceNode, packageFields, (*reader).packagesStep},
	{typeDownload, yaml.MappingNode, downloadFields, (*reader).downloadStep},
	{typeNpm, yaml.MappingNode, lockedPackageFields, (*reader).npmStep},
	{typePip, yaml.MappingNode, lockedPackageFields, (*reader).pipStep},
	{typeFiles, yaml.SequenceNode, placedFileFields, (*reader).filesStep},
	{typeRun, yaml.ScalarNode, nil, (*reader).runStep},
}

var (
	packageFields       = []string{"name", "version"}
	downloadFields      = []string{"url", "sha256", "to", "mode"}
	lockedPackageFields = []string{"package", "version", "lockfile"}
	placedFileFields    = []string{"from", "to", "mode"}
)

type stepType struct {
	name string
	// valueKind is the YAML shape read expects. For a list, fields are
	// the keys allowed in each entry.
	valueKind yaml.Kind
	fields    []string
	// read reads value, what the step works on; key is the type as the
	// file writes it, the place where the step begins.
	read func(r *reader, key, value *yaml.Node) Step
}

func stepTypeNames() []string {
	names := make([]string, len(stepTypes))
	for i, stepType := range stepTypes {
		names[i] = stepType.name
	}
	return names
}

func findStepType(node *yaml.Node) *stepType {
	if node.Kind == yaml.ScalarNode {
		for i := range stepTypes {
			if stepTypes[i].name == node.Value {
				return &stepTypes[i]
			}
		}
	}
	return nil
}

const runCommandAdvice = `Write "- run: |" and put the commands below it, indented further, one per line`

func (s *stepType) writingAdvice() string {
	header := "- " + s.name + ":"
	switch s.valueKind {
	case yaml.SequenceNode:
		return fmt.Sprintf(`Write %q and indent the list below %q. Start each entry with "- " and align its fields`, header, s.name)
	case yaml.ScalarNode:
		return runCommandAdvice
	default:
		return fmt.Sprintf(`Write %q and indent its fields below %q`, header, s.name)
	}
}

func (s *stepType) misplacedTypeAdvice() string {
	return `this step has a separate "type" field. ` + s.writingAdvice() + `. Remove the "type" field`
}

// steps reads the steps of a definition.
func (r *reader) steps(node *yaml.Node) []Step {
	entries, ok := r.list(node, field("steps"))
	if !ok {
		return nil
	}
	var steps []Step
	for _, entry := range entries {
		if step := r.step(entry); step != nil {
			steps = append(steps, step)
		}
	}
	return steps
}

// step reads one step: a mapping with one key, the type of the step, whose
// value holds what the step works on. It returns nil for a step whose type
// it could not tell.
func (r *reader) step(node *yaml.Node) Step {
	names := stepTypeNames()
	if r.reportMissingColonSpace(node, names) {
		return nil
	}
	if isNull(node) {
		r.problem(node, "this step is empty. Write a step here or remove this entry")
		return nil
	}
	if node.Kind == yaml.ScalarNode || node.Kind == yaml.SequenceNode {
		// Such as "- run" without its colon.
		r.problem(node, `a step must be written as "type: value", where the type is one of %s; this one is %s`, enumerate(names), kindName(node.Kind))
		return nil
	}
	if !r.kind(node, "a step", yaml.MappingNode, `written as "type: value"`) {
		return nil
	}
	// The content of a mapping is its keys and values in turn.
	if len(node.Content) == 0 {
		r.problem(node, "a step needs its type: one of %s", enumerate(names))
		return nil
	}
	if len(node.Content) > 2 {
		r.stepWithSeveralFields(node, names)
		return nil
	}
	key, value := node.Content[0], node.Content[1]
	if stepType := findStepType(key); stepType != nil {
		if isNull(value) && stepType.valueKind != yaml.ScalarNode {
			r.problem(key, "a %s step has no value. %s", stepType.name, stepType.writingAdvice())
			return nil
		}
		return stepType.read(r, key, value)
	}
	if named := stepTypeField(key, value); named != nil {
		r.problem(node, "%s", named.misplacedTypeAdvice())
		return nil
	}
	if meant, found := closest(key.Value, names); found && key.Kind == yaml.ScalarNode {
		r.problem(key, "unknown step type %s; did you mean %q? The step types are %s", quoted(key.Value), meant, enumerate(names))
		return nil
	}
	r.problem(key, "unknown step type %s; the step types are %s", quoted(key.Value), enumerate(names))
	return nil
}

// stepTypeField recognizes the spelling "type: download" and its equivalents.
func stepTypeField(key, value *yaml.Node) *stepType {
	if key.Kind == yaml.ScalarNode && key.Value == "type" {
		return findStepType(value)
	}
	return nil
}

// displayedStepFields caps the names shown in step diagnostics. The count
// still includes every field.
const displayedStepFields = 6

type stepFieldNames struct {
	count int
	first []string
}

func (f *stepFieldNames) add(name string) {
	f.count++
	if len(f.first) < displayedStepFields {
		f.first = append(f.first, quoted(name))
	}
}

func (f stepFieldNames) suffix(separator string) string {
	if f.count > len(f.first) {
		return ", including " + enumerate(f.first)
	}
	return separator + enumerate(f.first)
}

func (r *reader) stepWithSeveralFields(node *yaml.Node, names []string) {
	var written stepFieldNames
	var recognized, named *stepType
	var stepValue *yaml.Node
	types := 0
	for i := 0; i < len(node.Content); i += 2 {
		key := node.Content[i]
		if found := findStepType(key); found != nil {
			recognized = found
			stepValue = node.Content[i+1]
			types++
		}
		if found := stepTypeField(key, node.Content[i+1]); found != nil {
			named = found
		}
		written.add(key.Value)
	}
	if types == written.count {
		r.problem(node, `a step has one type. This entry has %d types%s. Start each step with "- " at the same indentation`, written.count, written.suffix(" named "))
		return
	}
	if types == 0 && named != nil {
		r.problem(node, "%s", named.misplacedTypeAdvice())
		return
	}
	fieldList := fmt.Sprintf("This entry has %d fields%s", written.count, written.suffix(" named "))
	if types == 1 {
		r.problem(node, "%q is the step type. %s. %s", recognized.name, fieldList, recognized.fieldRepairAdvice(node, stepValue))
		return
	}
	r.problem(node, "start each step with one of %s. %s", enumerate(names), fieldList)
}

// fieldRepairAdvice distinguishes outdented fields from extra fields. For a
// list, compare the outdented fields with the last entry.
func (s *stepType) fieldRepairAdvice(step, value *yaml.Node) string {
	if s.valueKind == yaml.SequenceNode && value.Kind == yaml.SequenceNode && len(value.Content) > 0 {
		value = value.Content[len(value.Content)-1]
	}
	filled := make(map[string]bool)
	if value.Kind == yaml.MappingNode {
		for i := 0; i < len(value.Content); i += 2 {
			if key := value.Content[i]; key.Kind == yaml.ScalarNode && slices.Contains(s.fields, key.Value) {
				filled[key.Value] = true
			}
		}
	}

	var extra stepFieldNames
	moveFields := false
	for i := 0; i < len(step.Content); i += 2 {
		key := step.Content[i]
		switch {
		case key.Kind == yaml.ScalarNode && key.Value == s.name:
			continue
		case key.Kind == yaml.ScalarNode && slices.Contains(s.fields, key.Value) && !filled[key.Value]:
			moveFields = true
		default:
			extra.add(key.Value)
		}
	}

	var advice []string
	if moveFields {
		advice = append(advice, s.writingAdvice())
	}
	if s.name == typeDownload && value.Kind == yaml.ScalarNode && !isNull(value) {
		advice = append(advice, `Put the download address in the "url" field`)
	}
	switch {
	case extra.count == 1:
		advice = append(advice, "Remove the extra field "+extra.first[0])
	case extra.count > 1:
		advice = append(advice, "Remove the extra fields"+extra.suffix(" "))
	}
	return strings.Join(advice, ". ")
}

func (r *reader) packagesStep(_, node *yaml.Node) Step {
	step := PackagesStep{}
	for _, entry := range r.filledList(node, "a packages step", "package") {
		const what = "a package"
		fields, ok := r.listEntryFields(entry, what, packageFields...)
		if !ok {
			continue
		}
		var pkg Package
		r.required(entry, entry, fields, what, "name")
		if value, set := fields["name"]; set {
			pkg.Name = r.packageName(entry, value, "name", distributionPackage)
		}
		if value, set := fields["version"]; set {
			pkg.Version = r.matching(value, field("version"), wrongDistributionVersion)
		} else if r.missing(entry, fields, "version") {
			r.problem(entry, `%s needs the field "version" with the exact version to install, such as "3.12.3-0ubuntu2"`, what)
		}
		step.Packages = append(step.Packages, pkg)
	}
	return step
}

func (r *reader) downloadStep(key, node *yaml.Node) Step {
	const what = "a download step"
	step := DownloadStep{Mode: defaultMode}
	fields, ok := r.fields(node, what, downloadFields...)
	if !ok {
		return step
	}
	r.required(key, node, fields, what, "url", "to")
	if value, set := fields["url"]; set {
		step.URL = r.downloadAddress(value)
	}
	if value, set := fields["sha256"]; set {
		step.SHA256 = r.sha256(value)
	} else if r.missing(node, fields, "sha256") {
		r.problem(key, `%s needs the field "sha256" with the SHA-256 checksum of the file; a download that cannot be checked is not installed`, what)
	}
	if value, set := fields["to"]; set {
		step.To = r.matching(value, field("to"), absolutePath)
	}
	if value, set := r.optional(fields, "mode"); set {
		step.Mode = r.matching(value, field("mode"), fileMode)
	}
	return step
}

func (r *reader) npmStep(key, node *yaml.Node) Step {
	return NpmStep(r.lockedPackageStep(key, node, "an npm step", npmPackage, wrongNpmVersion))
}

func (r *reader) pipStep(key, node *yaml.Node) Step {
	return PipStep(r.lockedPackageStep(key, node, "a pip step", pythonPackage, pythonVersion))
}

// versionInName matches the name of a package with a version behind it.
var versionInName = regexp.MustCompile(`^@?[^@=<>~^! ]+(@|[=<>~^!]=?)[0-9]`)

func (r *reader) packageName(entry, value *yaml.Node, name string, form textForm) string {
	if value.Kind == yaml.ScalarNode && versionInName.MatchString(value.Value) {
		// The repair already names the version field, so skip a second
		// message about it if it is missing.
		r.problem(value, `%s combines a package name and a version in %s. Keep just the name here and put the exact version in "version"`, field(name), quoted(value.Value))
		r.noteExplained(entry, "version")
		return ""
	}
	return r.matching(value, field(name), form)
}

// archiveFile matches the name of an npm or a Python package that its
// package manager would read as an archive file.
var archiveFile = regexp.MustCompile(`\.(tgz|tar|tar\.gz)$`)

// lockedPackage is what an npm step and a pip step hold alike.
type lockedPackage struct {
	Package  string
	Version  string
	Lockfile string
}

// lockedPackageStep reads an npm step or a pip step; what names the step,
// and the forms say how its package manager writes names and versions.
func (r *reader) lockedPackageStep(key, node *yaml.Node, what string, name, version textForm) lockedPackage {
	var install lockedPackage
	fields, ok := r.fields(node, what, lockedPackageFields...)
	if !ok {
		return install
	}
	if value, set := fields["package"]; set {
		install.Package = r.packageName(node, value, "package", name)
		if archiveFile.MatchString(install.Package) {
			r.problem(value, `field "package" must be the name of a package, but %s ends like an archive file`, quoted(install.Package))
			install.Package = ""
		}
	}
	r.required(key, node, fields, what, "package", "version")
	if value, set := fields["version"]; set {
		install.Version = r.matching(value, field("version"), version)
	}
	if value, set := fields["lockfile"]; set {
		install.Lockfile = r.matching(value, field("lockfile"), relativePath)
	} else if r.missing(node, fields, "lockfile") {
		r.problem(key, `%s needs the field "lockfile" with the path of the lockfile in the folder of the definition; an install without a lockfile is not run`, what)
	}
	return install
}

func (r *reader) filesStep(_, node *yaml.Node) Step {
	step := FilesStep{}
	for _, entry := range r.filledList(node, "a files step", "file") {
		const what = "a file"
		fields, ok := r.listEntryFields(entry, what, placedFileFields...)
		if !ok {
			continue
		}
		file := File{Mode: defaultMode}
		r.required(entry, entry, fields, what, "from", "to")
		if value, set := fields["from"]; set {
			file.From = r.matching(value, field("from"), relativePath)
		}
		if value, set := fields["to"]; set {
			file.To = r.matching(value, field("to"), absolutePath)
		}
		if value, set := r.optional(fields, "mode"); set {
			file.Mode = r.matching(value, field("mode"), fileMode)
		}
		step.Files = append(step.Files, file)
	}
	return step
}

func (r *reader) runStep(key, node *yaml.Node) Step {
	switch {
	case isNull(node) || node.Kind == yaml.ScalarNode && node.ShortTag() == "!!str" && strings.Trim(node.Value, " \n") == "":
		r.problem(key, "a run step has no commands. %s", runCommandAdvice)
		return RunStep{}
	case node.Kind == yaml.SequenceNode || node.Kind == yaml.MappingNode:
		// A list is an easy mistake: the command of a service is one.
		r.problem(key, "a run step must contain its commands as text. It contains %s. %s", kindName(node.Kind), runCommandAdvice)
		return RunStep{}
	case node.Kind == yaml.ScalarNode && r.runJoinsLines(node):
		r.problem(key, "YAML can join the lines of this run step. %s", runCommandAdvice)
		return RunStep{}
	}
	command, _ := r.text(node, "a run step", textRule{lines: true, lineLimit: longestCommandLine})
	return RunStep{Command: command}
}

// runJoinsLines distinguishes values written on one source line from forms
// YAML can fold. A literal block keeps its source line breaks.
func (r *reader) runJoinsLines(node *yaml.Node) bool {
	if r.tagReported(node) || node.Anchor != "" {
		return false // plainYAML already reported the tag or anchor
	}
	switch node.Style {
	case yaml.LiteralStyle:
		return false
	case yaml.FoldedStyle:
		return true
	}
	line := r.characters(node.Line)
	if node.Column < 1 || node.Column > len(line) {
		return false
	}
	start := line[node.Column-1:]
	if node.Style == yaml.SingleQuotedStyle || node.Style == yaml.DoubleQuotedStyle {
		return !quoteClosesOnLine(start)
	}
	// An unquoted value on one line is a prefix of that source line. Walk
	// the value itself so entries on a long shared line do not rescan it.
	for _, char := range node.Value {
		if len(start) == 0 || start[0] != char {
			return true
		}
		start = start[1:]
	}
	return false
}

func quoteClosesOnLine(start []rune) bool {
	quote := start[0]
	for i := 1; i < len(start); i++ {
		switch {
		case quote == '"' && start[i] == '\\':
			i++ // a double-quoted escape
		case start[i] == quote:
			if quote == '\'' && i+1 < len(start) && start[i+1] == quote {
				i++ // two single quotes encode one quote
				continue
			}
			return true
		}
	}
	return false
}

// downloadAddress reads the address of a download.
func (r *reader) downloadAddress(node *yaml.Node) string {
	const what = `field "url" of a download step`
	return r.textWithForm(node, what, func(value string) string {
		if _, wrong := downloadHost(value); wrong != "" {
			r.problem(node, "%s: the address %s", what, wrong)
			return ""
		}
		return value
	})
}

// downloadHost returns the validated address's host in lower case. If the
// address is invalid, it returns an empty host and a reason that completes
// the sentence "the address ...".
func downloadHost(address string) (string, string) {
	rest, isHTTPS := strings.CutPrefix(address, "https://")
	if !isHTTPS {
		if strings.HasPrefix(address, " ") {
			return "", `has leading spaces. Remove leading spaces and start the address with "https://"`
		}
		return "", `does not start with "https://". Write the HTTPS address of a file, such as https://example.com/downloads/tool`
	}
	host, suffix := rest, ""
	if end := strings.IndexAny(rest, "/?#"); end >= 0 {
		host, suffix = rest[:end], rest[end:]
	}
	path, hasPath := strings.CutPrefix(suffix, "/")
	file, _, _ := strings.Cut(path, "?")
	switch {
	case strings.HasPrefix(host, "["):
		return "", "names an IP address in place of a host. Use the host name"
	case strings.Contains(host, "@"):
		return "", `holds a user name or a password before the host name. Put the host name directly after "https://" without credentials`
	case strings.Contains(host, ":"):
		if strings.ContainsRune(suffix, '@') {
			return "", `has an invalid part before the path. Remove any user name, password or port and put the host name directly after "https://"`
		}
		return "", `holds a port behind the host name. Remove the ":" and the port number`
	case host == "":
		return "", `names no host behind "https://". Put a full host name, such as example.com, directly after "https://"`
	case !hasPath || file == "":
		return "", `has no file path directly after the host name. Put a path that names a file, such as "/downloads/tool", before any "?" or "#"`
	case strings.Contains(path, "#"):
		return "", `holds a part behind "#", which is never sent to the server. Remove it`
	}
	name, wrong := hostName(host)
	if wrong != "" {
		return "", "names a host that " + wrong
	}
	if httpsPath.MatchString(path) {
		decoded, _ := url.PathUnescape(file) // httpsPath checked every escape.
		switch decoded[strings.LastIndexByte(decoded, '/')+1:] {
		case "", ".", "..":
			return "", `has no file name at the end of its path. Use a path such as "/downloads/tool"`
		}
		return name, ""
	}
	if badEscape.MatchString(path) {
		return "", `holds a "%" that does not start an escape for a printable ASCII character. Use escapes from %20 to %7E`
	}
	const allowed = "Behind the host name, an address in a definition holds letters from a to z, digits, " +
		`the characters / . _ ~ - + , : @ = & ? and escapes from %20 to %7E`
	other := strings.TrimLeft(path, addressCharacters)
	if strings.HasPrefix(other, " ") {
		return "", "holds a space, which an address writes as %20. " + allowed
	}
	// The valid prefix is ASCII, so bytes and characters count the same.
	position := len(address) - len(other) + 1
	return "", fmt.Sprintf("holds a character outside the allowed set at position %d. %s", position, allowed)
}

// addressCharacters are the characters of the path and the query of an
// address, with the "%" of an escape.
const addressCharacters = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/._~+,:@=&?-%"

// sha256 reads a SHA-256 checksum and returns it in lower case.
func (r *reader) sha256(node *yaml.Node) string {
	const rule = `field "sha256" must be a SHA-256 checksum, 64 characters from 0-9 and a-f`
	return r.textWithForm(node, field("sha256"), func(value string) string {
		value = strings.ToLower(value)
		switch {
		case !hexadecimal.MatchString(value):
			r.problem(node, "%s. It holds other characters", rule)
			return ""
		case len(value) != 64:
			r.problem(node, "%s. It has %d characters", rule, len(value))
			return ""
		}
		return value
	})
}

// wrongDistributionVersion checks the syntax used by dpkg. The first
// colon separates the numeric epoch, and the last hyphen introduces a
// revision whose characters do not include colons.
func wrongDistributionVersion(value string) string {
	if epoch, body, found := strings.Cut(value, ":"); found {
		if epoch == "" || strings.Trim(epoch, "0123456789") != "" {
			return "use digits before the first colon for the epoch"
		}
		// dpkg caps the epoch at INT_MAX on the supported platforms.
		if _, err := strconv.ParseUint(epoch, 10, 31); err != nil {
			return "use an epoch of at most 2147483647 before the first colon"
		}
		value = body
	}
	if !distributionVersionShape.MatchString(value) {
		return `be one exact version of a distribution package, such as "3.12.3-0ubuntu2". Start the part after any epoch with a digit, use only ASCII letters, digits and . + ~ : -, and end with a letter, digit, + or ~`
	}
	hyphen := strings.LastIndexByte(value, '-')
	if hyphen >= 0 && strings.ContainsRune(value[hyphen+1:], ':') {
		return "have no colon in the revision after the last hyphen"
	}
	return ""
}

// wrongNpmVersion checks an exact SemVer pin, with node-semver's length
// limit and maximum safe integer for each of the three core numbers.
func wrongNpmVersion(value string) string {
	if len(value) > 256 {
		return "use at most 256 characters for an npm version"
	}
	parts := npmVersionShape.FindStringSubmatch(value)
	if parts == nil {
		return `be one exact version of an npm package, such as "5.6.2" or "5.6.2-beta.1"`
	}
	for _, part := range parts[1:4] {
		if len(part) > 1 && part[0] == '0' {
			return "have no leading zeroes in the three numbers before any suffix"
		}
		if _, err := strconv.ParseUint(part, 10, 53); err != nil {
			return "use numbers up to 9007199254740991 before any suffix"
		}
	}
	for _, suffix := range parts[4:] {
		if suffix == "" {
			continue
		}
		for part := range strings.SplitSeq(suffix[1:], ".") {
			if part == "" {
				return "have no empty parts in a prerelease or build suffix"
			}
			if suffix[0] == '-' && len(part) > 1 && part[0] == '0' && strings.Trim(part, "0123456789") == "" {
				return "have no leading zeroes in a numeric prerelease part"
			}
		}
	}
	return ""
}

// The forms of the values of steps. The paths are plain on purpose: a path
// that needs no quoting cannot be read in two ways by the programs that
// later run the steps.
var (
	// The path and query use literal characters from addressCharacters
	// or escapes for printable ASCII characters.
	httpsPath = regexp.MustCompile(`^(?:[A-Za-z0-9/._~+,:@=&?-]|%(?:[2-6][0-9A-Fa-f]|7[0-9A-Ea-e]))+$`)
	// badEscape matches a "%" that starts no such escape.
	badEscape   = regexp.MustCompile(`%(?:[^2-7]|$|[2-6](?:[^0-9A-Fa-f]|$)|7(?:[^0-9A-Ea-e]|$))`)
	hexadecimal = regexp.MustCompile(`^[0-9a-f]*$`)

	distributionVersionShape = regexp.MustCompile(`^[0-9](?:[A-Za-z0-9.+~:-]*[A-Za-z0-9+~])?$`)
	npmVersionShape          = regexp.MustCompile(`^([0-9]+)\.([0-9]+)\.([0-9]+)(-[0-9A-Za-z.-]*)?(\+[0-9A-Za-z.-]*)?$`)

	// The names and versions of the three kinds of package. Each version
	// form admits one exact version and none of the ways to write a range.
	// Each name form keeps out what is known to make a package manager read
	// a name as something else: a leading "-" (an option), a trailing "-"
	// (apt: remove the package) and an address; archiveFile keeps out the
	// endings of an archive file for npm and pip. Whoever hands a name to a
	// package manager still passes it as one argument, never through a shell.
	distributionPackage = patternForm(
		`^[a-z0-9][a-z0-9+.-]*[a-z0-9+]$`,
		"be a distribution package name with at least two characters drawn from lower-case letters, digits and + . -, with a letter or digit at the start and none of . - at the end",
	)
	npmPackage = patternForm(
		`^(@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*$`,
		"be the name of an npm package, such as typescript or @scope/name: lower-case letters from a to z, digits and the characters . _ -, with a letter or digit at the start",
	)
	pythonPackage = patternForm(
		`^[A-Za-z0-9]([A-Za-z0-9._-]*[A-Za-z0-9])?$`,
		"be the name of a Python package: letters, digits and the characters . _ - with a letter or digit at both ends",
	)
	pythonVersion = patternForm(
		`^([0-9]+!)?[0-9]+(\.[0-9]+)*((a|b|rc)[0-9]+)?(\.post[0-9]+)?(\.dev[0-9]+)?$`,
		`be one exact version of a Python package with lower-case suffixes, such as "0.6.9" or "1.0.0rc1"`,
	)

	absolutePath = patternForm(
		`^(/`+pathPart+`)+$`,
		`be an absolute path such as /usr/local/bin/tool, made of parts between single "/" that hold letters, digits and the characters . _ + @ - and do not start with "-", without "." or ".." as a part`,
	)
	relativePath = patternForm(
		`^`+pathPart+`(/`+pathPart+`)*$`,
		`be a path inside the folder of the definition, such as files/tool.conf, made of parts between single "/" that hold letters, digits and the characters . _ + @ - and do not start with "-", without "." or ".." as a part`,
	)
	// A mode gives nobody but the owner the right to write, and no special
	// right such as running with the rights of the owner (set-user-ID). A
	// typed step can therefore not place a file that every user of a
	// sandbox, an agent included, may change; that takes a run step, which
	// a preview highlights.
	fileMode = patternForm(
		`^0[0-7][0145][0145]$`,
		`be the permissions of the file as four digits in quotes, such as "0644" or "0755": a 0, a digit from 0 to 7 for the owner, and for the group and for everyone else one of 0, 1, 4 and 5, which give no right to write`,
	)
)

// pathPart matches one part of a path: letters, digits and . _ + @ -, but
// neither "." nor ".." and nothing that starts with "-", which a program
// could read as an option.
const pathPart = `(?:[A-Za-z0-9_+@][A-Za-z0-9._+@-]*|\.[A-Za-z0-9_+@-][A-Za-z0-9._+@-]*|\.\.[A-Za-z0-9._+@-]+)`
