package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/grauzone-labs/prompt-jail/internal/definition"
	"github.com/grauzone-labs/prompt-jail/internal/terminal"
)

// definitionGuide is where the format of a definition is described: the
// guide on the main branch, which describes the schema of the newest build.
// The first release has to point this at the guide of its own version
// instead (issue #57), so that a released program never names a guide for a
// later schema.
const definitionGuide = "https://github.com/grauzone-labs/prompt-jail/blob/main/docs/definitions.md"

func newDefinitionCommand(options *globalOptions) *cobra.Command {
	group := commandGroup(&cobra.Command{
		Use:   "definition [command] [options]",
		Short: "Check what a module, agent or tool would install",
		Long: `Work with definitions.

A definition describes one piece of software that can be installed into a
sandbox: a module (a set of software for one kind of work, such as Python),
an agent (an AI coding agent) or a tool (a program that manages or analyses
the work of agents). It is a YAML file that lists the steps which install the
software, the services it runs and the hosts it needs: the names of the
servers on the network that it reaches.

A definition is not the file sandbox.yaml, which describes a whole sandbox.

The format of a definition is described at
` + definitionGuide,
		Example: `  # Show what the definition in team-tools.yaml installs
  prompt-jail definition preview team-tools.yaml`,
	})
	group.AddCommand(newDefinitionPreviewCommand(options))
	return group
}

func newDefinitionPreviewCommand(options *globalOptions) *cobra.Command {
	return readOnly(&cobra.Command{
		Use:   "preview <file> [options]",
		Short: "Show what a definition installs",
		Long: `Show what a definition installs, without installing anything.

<file> is the YAML file that holds the definition. The command reads the
file, checks it against the format and prints:

  - the steps that install the software, in the order they run
  - the services: programs that keep running in the sandbox
  - the build-time hosts: the only hosts the steps may reach while they run
  - the runtime hosts: the hosts the sandbox may reach from the moment the
    software is installed in it until it is removed

"packages", "download", "npm", "pip" and "files" are typed steps. Their
fields show what they install. Installing a package can run its own code.

A "run" step is free-form: it runs commands as they are written, so prompt-jail
cannot tell what it installs or changes. The preview names every free-form
step at the top, starts each of its rows with "!!" and numbers the lines of
its commands. It ends with a reminder to review those commands. With
--output json, "freeFormSteps" lists the numbers of the free-form steps.

A service can run any program too, a shell with commands included. The
preview shows its whole command and the user it runs as, without "!!".

No row of the preview is wider than 80 columns. Read it in a terminal that
is at least that wide: a narrower one breaks the rows again, and the rest
of a row then stands at the left margin without its "!!".

A file that breaks the format is refused. The command lists the first 20
problems and includes a line number where it can identify one. Common
problems include unknown fields, packages without exact versions, downloads
without a checksum and npm or pip installs without a lockfile.

The command only reads the file: it installs nothing, downloads nothing and
changes nothing, with and without --dry-run. It does not open the files that
the definition names, such as a lockfile: the preview shows their paths, not
what they hold.

The format of a definition is described at
` + definitionGuide,
		Example: `  # Show what the definition in team-tools.yaml installs
  prompt-jail definition preview team-tools.yaml

  # Show it as JSON, for scripts
  pjail definition preview team-tools.yaml --output json

  # Use -- before a file name that starts with a dash, or write ./-test.yaml
  prompt-jail definition preview -- -test.yaml`,
		Args: func(cmd *cobra.Command, args []string) error {
			switch len(args) {
			case 0:
				return newUsageError(cmd, `"definition preview" needs the file that holds the definition, as in "prompt-jail definition preview team-tools.yaml"`)
			case 1:
				return nil
			}
			return newUsageError(cmd, "unexpected argument %q", args[1])
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			parsed, err := readDefinition(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return options.print(cmd.OutOrStdout(), newDefinitionPreview(parsed))
		},
	})
}

// problemsShown is how many problems of a file an error message lists. A
// file can have a problem on every line.
const problemsShown = 20

// readDefinition reads the definition in the file at path.
func readDefinition(ctx context.Context, path string) (*definition.Definition, error) {
	data, err := interruptibleRead(ctx, func() ([]byte, error) {
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		// One byte more than a definition may have is enough for Parse to refuse
		// the file, however large it is.
		return io.ReadAll(io.LimitReader(file, definition.MaxSize+1))
	})
	if err != nil {
		return nil, unreadableDefinition(path, err)
	}
	parsed, err := definition.Parse(data)
	var invalid *definition.InvalidError
	switch {
	case errors.As(err, &invalid):
		return nil, withCode(codeDefinitionInvalid, invalidDefinition(path, invalid))
	case err != nil:
		return nil, err
	}
	return parsed, nil
}

// unreadableDefinition words the error of the operating system for a file
// that could not be read, without the name of the system call.
func unreadableDefinition(path string, err error) error {
	var failed *fs.PathError
	if errors.As(err, &failed) {
		err = failed.Err
	}
	return withCode(codeFileUnreadable, fmt.Errorf("cannot read the definition %q: %w", path, err))
}

// definitionProblems introduces the list of validation problems in text.
// In JSON the message stands alone beside the details array.
type definitionProblems struct{ *detailedError }

var _ diagnosticError = (*definitionProblems)(nil)

func (e *definitionProblems) Unwrap() error { return e.detailedError }

func (e *definitionProblems) addDetails(format outputFormat, problem *diagnostic) {
	if format == formatText && len(e.details) > 0 {
		problem.Message += ":"
	}
	e.detailedError.addDetails(format, problem)
}

// invalidDefinition reports the problems of the file at path, the first
// problemsShown of them line by line.
func invalidDefinition(path string, invalid *definition.InvalidError) *definitionProblems {
	problems := invalid.Problems
	summary := fmt.Sprintf("%q is not a valid definition (%s reported)", path, counted(len(problems), "problem"))
	var details []string
	for i, problem := range problems {
		if i == problemsShown {
			details = append(details, "and "+counted(len(problems)-problemsShown, "more problem"))
			break
		}
		details = append(details, problem.String())
	}
	return &definitionProblems{&detailedError{summary: summary, details: details, cause: invalid}}
}

// counted writes a number of things: "1 problem", "2 problems".
func counted(number int, thing string) string {
	if number == 1 {
		return "1 " + thing
	}
	return strconv.Itoa(number) + " " + thing + "s"
}

// definitionPreview is the result of "definition preview": what a
// definition installs.
//
// The types below, and nothing in the definition package, decide the JSON
// form of the result, which scripts depend on. A field that a later change
// adds to a step or to a service of a definition reaches the output only
// when it is added here as well.
type definitionPreview struct {
	Schema      int             `json:"schema"`
	Kind        definition.Kind `json:"kind"`
	Name        string          `json:"name"`
	Version     string          `json:"version"`
	Description string          `json:"description"`
	Steps       []previewStep   `json:"steps"`
	// FreeFormSteps holds the numbers of the steps that are free-form, so
	// that a script need not walk the steps to find out whether there is one.
	FreeFormSteps []int            `json:"freeFormSteps"`
	Services      []previewService `json:"services"`
	Hosts         previewHosts     `json:"hosts"`
}

// previewStep is one step of a preview.
type previewStep struct {
	// Number is the place of the step in the order the steps run, from 1.
	Number   int    `json:"step"`
	Type     string `json:"type"`
	FreeForm bool   `json:"freeForm"`
	// Details holds what the step works on, in the type for its type of
	// step: packagesDetails, downloadDetails and so on.
	Details any `json:"details"`

	// The text form of the step: the row that says what it does and, below
	// it, the rows that say to what. For a free-form step the rows are the
	// lines of its commands.
	title string
	rows  []stepRow
}

// stepRow is one row of the text form of a step.
type stepRow struct {
	// label says what the value is, such as "from"; prompt-jail writes it.
	// It ends in the spaces that line the values of a step up.
	label string
	// value comes from the definition. It is not yet safe to print.
	value string
}

// The details of each type of step.
type (
	packagesDetails struct {
		Packages []packageDetails `json:"packages"`
	}
	packageDetails struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	downloadDetails struct {
		URL string `json:"url"`
		// Host is the host of URL, which is a build-time host.
		Host   string `json:"host"`
		SHA256 string `json:"sha256"`
		To     string `json:"to"`
		// Mode is always there: the default when the definition names none.
		Mode string `json:"mode"`
	}
	// lockedPackageDetails are the details of an npm step and of a pip step.
	lockedPackageDetails struct {
		Package  string `json:"package"`
		Version  string `json:"version"`
		Lockfile string `json:"lockfile"`
	}
	filesDetails struct {
		Files []fileDetails `json:"files"`
	}
	fileDetails struct {
		From string `json:"from"`
		To   string `json:"to"`
		// Mode is always there: the default when the definition names none.
		Mode string `json:"mode"`
	}
	runDetails struct {
		Command string `json:"command"`
	}
	// unknownDetails are the details of a type of step that the preview
	// does not know yet: an empty object.
	unknownDetails struct{}
)

// previewService is one service of a preview.
type previewService struct {
	Name    string   `json:"name"`
	Command []string `json:"command"`
	User    string   `json:"user"`
}

// previewHosts are the hosts that prompt-jail derives from a definition.
type previewHosts struct {
	Build   []string `json:"build"`
	Runtime []string `json:"runtime"`
}

func newDefinitionPreview(parsed *definition.Definition) definitionPreview {
	preview := definitionPreview{
		Schema:        parsed.Schema,
		Kind:          parsed.Kind,
		Name:          parsed.Name,
		Version:       parsed.Version,
		Description:   parsed.Description,
		Steps:         []previewStep{},
		FreeFormSteps: []int{},
		Services:      []previewService{},
		Hosts:         previewHosts{Build: parsed.BuildHosts(), Runtime: parsed.RuntimeHosts()},
	}
	for i, step := range parsed.Steps {
		shown := newPreviewStep(step)
		shown.Number = i + 1
		preview.Steps = append(preview.Steps, shown)
		if shown.FreeForm {
			preview.FreeFormSteps = append(preview.FreeFormSteps, shown.Number)
		}
	}
	for _, service := range parsed.Services {
		preview.Services = append(preview.Services, previewService{Name: service.Name, Command: service.Command, User: service.User})
	}
	return preview
}

// newPreviewStep says what a step does, in the text form and in the JSON
// form. Its number is left to the caller.
func newPreviewStep(step definition.Step) previewStep {
	shown := previewStep{Type: step.Type(), FreeForm: step.FreeForm()}
	switch step := step.(type) {
	case definition.PackagesStep:
		details := packagesDetails{Packages: []packageDetails{}}
		for _, pkg := range step.Packages {
			details.Packages = append(details.Packages, packageDetails{Name: pkg.Name, Version: pkg.Version})
			shown.rows = append(shown.rows, stepRow{value: pkg.Name + " " + pkg.Version})
		}
		shown.title, shown.Details = "Install distribution packages, each in exactly this version", details
	case definition.DownloadStep:
		shown.title = "Download a file and check it against its checksum"
		shown.rows = []stepRow{
			{"from    ", step.URL},
			{"to      ", step.To + " (mode " + step.Mode + ")"},
			{"sha256  ", step.SHA256}, // with the indentation, 80 columns
		}
		host, _ := step.Host()
		shown.Details = downloadDetails{URL: step.URL, Host: host, SHA256: step.SHA256, To: step.To, Mode: step.Mode}
	case definition.NpmStep:
		shown.lockedPackage("an npm", lockedPackageDetails(step))
	case definition.PipStep:
		shown.lockedPackage("a Python", lockedPackageDetails(step))
	case definition.FilesStep:
		details := filesDetails{Files: []fileDetails{}}
		for _, file := range step.Files {
			details.Files = append(details.Files, fileDetails{From: file.From, To: file.To, Mode: file.Mode})
			shown.rows = append(shown.rows, stepRow{value: file.From + " -> " + file.To + " (mode " + file.Mode + ")"})
		}
		shown.title, shown.Details = "Place files from the folder of the definition", details
	case definition.RunStep:
		shown.title = "FREE-FORM: run these commands as they are written"
		for _, line := range strings.Split(strings.TrimSuffix(step.Command, "\n"), "\n") {
			shown.rows = append(shown.rows, stepRow{value: line})
		}
		shown.Details = runDetails{Command: step.Command}
	default:
		// A type of step that this function does not know yet must not look
		// harmless: without this row, the preview would show nothing for it.
		shown.title = fmt.Sprintf("A step of the type %q, which this preview cannot show", step.Type())
		shown.Details = unknownDetails{}
	}
	return shown
}

// lockedPackage fills in an npm step or a pip step; kind names the package
// with its article.
func (s *previewStep) lockedPackage(kind string, details lockedPackageDetails) {
	s.title = "Install " + kind + " package and what it needs, as its lockfile lists them"
	s.rows = []stepRow{
		{"package   ", details.Package + " " + details.Version},
		{"lockfile  ", details.Lockfile},
	}
	s.Details = details
}

// freeFormMark starts the rows of each free-form step and the notices
// about those steps. The mark identifies text that needs a closer look.
const freeFormMark = "!!"

// text lays the preview out for a reader. Every value comes from the file
// of the definition, which prompt-jail did not write. So each value goes
// through terminal.Line and stands on rows of its own, which previewRows
// breaks before the terminal does. The commands of a free-form step are
// split into their lines first; each row of them gets the mark, and each
// line its number, so that no command can put a row of its own into the
// preview and a line that was broken cannot pass for two. A break leaves
// no character out; see brokenInto.
func (p definitionPreview) text() string {
	var rows previewRows
	component := terminal.Line(string(p.Kind))
	rows.add("", "    ", capitalised(component)+" "+p.Name+", version "+p.Version)
	rows.add("  ", "    ", "Its description: "+strconv.Quote(p.Description))

	if len(p.FreeFormSteps) > 0 {
		rows.blank()
		rows.words(freeFormMark+" ", freeFormWarning(p.FreeFormSteps))
	}

	rows.blank()
	rows.add("", "", "Steps, in the order they run:")
	rows.blank()
	for _, step := range p.Steps {
		mark := "  "
		if step.FreeForm {
			mark = freeFormMark
		}
		number := fmt.Sprintf("%s%2d. ", mark, step.Number)
		rows.add(number, mark+strings.Repeat(" ", len(number)-len(mark)), step.title)
		for i, row := range step.rows {
			if !step.FreeForm {
				// A value that goes on stands two columns further right,
				// below its label.
				rows.add(mark+"      "+row.label, mark+"        ", row.value)
				continue
			}
			// The number of the line, as wide as the largest one.
			width := len(strconv.Itoa(len(step.rows)))
			rows.add(fmt.Sprintf("%s    %*d  ", mark, width, i+1), mark+strings.Repeat(" ", 4+width+2), row.value)
		}
	}
	if len(p.Steps) == 0 {
		rows.add("  ", "", "none")
	}

	rows.blank()
	rows.add("", "", "Services, which run in the sandbox as long as the "+component+" is installed:")
	rows.blank()
	for _, service := range p.Services {
		rows.add("  ", "      ", service.Name+"  "+commandLine(service.Command)+" (as user "+service.User+")")
	}
	if len(p.Services) == 0 {
		rows.add("  ", "", "none")
	}

	rows.blank()
	rows.add("", "", "Build-time hosts, which the steps may reach while they run:")
	rows.blank()
	rows.hosts(p.Hosts.Build)
	rows.blank()
	rows.add("", "", "Runtime hosts, which the sandbox may reach as long as the "+component+" is installed:")
	rows.blank()
	rows.hosts(p.Hosts.Runtime)
	if len(p.FreeFormSteps) > 0 {
		rows.blank()
		rows.add(freeFormMark+" ", freeFormMark+" ", "Review the free-form commands marked above.")
	}
	// print adds the last line break.
	return strings.TrimSuffix(rows.text.String(), "\n")
}

// hosts lists hosts one on a row.
func (r *previewRows) hosts(hosts []string) {
	for _, host := range hosts {
		r.add("  ", "      ", host)
	}
	if len(hosts) == 0 {
		r.add("  ", "", "none")
	}
}

// freeFormWarning is the paragraph at the top of a preview that names the
// free-form steps.
func freeFormWarning(steps []int) string {
	if len(steps) == 1 {
		return fmt.Sprintf("Step %d is a free-form step: it runs commands as they are written, so prompt-jail cannot tell what it installs or changes. "+
			"Read its commands below before you trust this definition.", steps[0])
	}
	numbers := make([]string, len(steps))
	for i, step := range steps {
		numbers[i] = strconv.Itoa(step)
	}
	last := len(numbers) - 1
	return "Steps " + strings.Join(numbers[:last], ", ") + " and " + numbers[last] +
		" are free-form steps: they run commands as they are written, so prompt-jail cannot tell what they install or change. " +
		"Read their commands below before you trust this definition."
}

// commandLine writes the program and the arguments of a service on one
// line. An argument that holds anything but plain characters stands in
// quotes, so that the reader sees where it starts and ends.
func commandLine(command []string) string {
	words := make([]string, len(command))
	for i, word := range command {
		if word == "" || strings.Trim(word, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./=:@+,") != "" {
			word = strconv.Quote(word)
		}
		words[i] = word
	}
	return strings.Join(words, " ")
}

// capitalised returns word, an ASCII word, with a capital first letter.
func capitalised(word string) string {
	if word == "" {
		return word
	}
	return strings.ToUpper(word[:1]) + word[1:]
}
