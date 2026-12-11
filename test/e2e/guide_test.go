package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The guide to definitions shows two files and what the program prints for
// them. These tests run the program on those files and compare its output
// with the examples in the guide.
var definitionGuide = filepath.Join(repositoryRoot, "docs", "definitions.md")

// guideBlocks returns the code blocks of the guide that are fenced with the
// given language, in their order, each without its fence.
func guideBlocks(t *testing.T, path, language string) []string {
	t.Helper()
	guide, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var blocks []string
	rest := strings.ReplaceAll(string(guide), "\r\n", "\n")
	for {
		_, after, found := strings.Cut(rest, "\n```"+language+"\n")
		if !found {
			return blocks
		}
		block, tail, closed := strings.Cut(after, "\n```\n")
		if !closed {
			t.Fatalf("a %s block of %s has no closing fence", language, path)
		}
		blocks = append(blocks, block+"\n")
		rest = "\n" + tail
	}
}

// guideFile returns the YAML block of the guide that holds line, the file
// the guide calls by another name in its text.
func guideFile(t *testing.T, line string) string {
	t.Helper()
	for _, block := range guideBlocks(t, definitionGuide, "yaml") {
		if strings.Contains(block, "\n"+line+"\n") {
			return block
		}
	}
	t.Fatalf("%s has no YAML block with the line %q", definitionGuide, line)
	return ""
}

// guideSession returns what the guide shows below the command line command:
// the rest of the console block that starts with it.
func guideSession(t *testing.T, command string) string {
	t.Helper()
	for _, block := range guideBlocks(t, definitionGuide, "console") {
		if printed, found := strings.CutPrefix(block, "$ "+command+"\n"); found {
			return printed
		}
	}
	t.Fatalf("%s has no console block that starts with %q", definitionGuide, "$ "+command)
	return ""
}

func TestGuideBlocksReadCRLF(t *testing.T) {
	path := filepath.Join(t.TempDir(), "guide.md")
	const guide = "# Examples\r\n\r\n```yaml\r\nschema: 1\r\n```\r\n\r\n```yaml\r\nschema: 2\r\n```\r\n"
	if err := os.WriteFile(path, []byte(guide), 0600); err != nil {
		t.Fatal(err)
	}
	if got, want := guideBlocks(t, path, "yaml"), []string{"schema: 1\n", "schema: 2\n"}; !reflect.DeepEqual(got, want) {
		t.Errorf("blocks = %q, want %q", got, want)
	}
}

func TestGuideShowsThePreviewThatTheProgramPrints(t *testing.T) {
	file := writeDefinition(t, "team-tools.yaml", guideFile(t, "name: team-tools"))

	got := promptJail(t, "definition", "preview", file)

	want := invocation{stdout: guideSession(t, "prompt-jail definition preview team-tools.yaml")}
	if got != want {
		t.Errorf("definition preview of the example in the guide = %v\nstdout:\n%s\nthe guide shows:\n%s", got, got.stdout, want.stdout)
	}
}

// The guide shows the JSON form laid out over several lines and with some of
// the steps. Every step it shows must be a step of the real result, and
// everything else must be the same.
func TestGuideShowsTheJSONThatTheProgramPrints(t *testing.T) {
	file := writeDefinition(t, "team-tools.yaml", guideFile(t, "name: team-tools"))
	blocks := guideBlocks(t, definitionGuide, "json")
	if len(blocks) != 1 {
		t.Fatalf("%s has %d JSON blocks, want the one that shows the result", definitionGuide, len(blocks))
	}
	var shown, printed map[string]any
	if err := json.Unmarshal([]byte(blocks[0]), &shown); err != nil {
		t.Fatalf("the JSON block of the guide: %v", err)
	}

	got := promptJail(t, "definition", "preview", file, "--output", "json")

	if err := json.Unmarshal([]byte(got.stdout), &printed); err != nil {
		t.Fatalf("definition preview --output json = %v: %v", got, err)
	}
	shownSteps, _ := shown["steps"].([]any)
	printedSteps, _ := printed["steps"].([]any)
	if len(shownSteps) == 0 {
		t.Errorf("the JSON block of the guide shows no steps")
	}
	for _, step := range shownSteps {
		number, _ := step.(map[string]any)["step"].(float64)
		if index := int(number) - 1; index < 0 || index >= len(printedSteps) || !reflect.DeepEqual(step, printedSteps[index]) {
			t.Errorf("the guide shows the step %v, which the program does not print:\n%s", step, got.stdout)
		}
	}
	delete(shown, "steps")
	delete(printed, "steps")
	if !reflect.DeepEqual(shown, printed) {
		t.Errorf("apart from the steps, the guide shows %v and the program prints %v", shown, printed)
	}
}

func TestGuideShowsTheProblemsThatTheProgramPrints(t *testing.T) {
	file := writeDefinition(t, "broken.yaml", guideFile(t, "name: broken"))

	got := promptJail(t, "definition", "preview", file)

	// The guide runs the command in the folder of the file.
	got.stderr = strings.ReplaceAll(got.stderr, file, "broken.yaml")
	want := invocation{stderr: guideSession(t, "prompt-jail definition preview broken.yaml"), exitCode: 1}
	if got != want {
		t.Errorf("definition preview of the broken example in the guide = %v, the guide shows %v", got, want)
	}
}

// In a table, a "|" ends a cell also where it stands in a code span, so a
// row with one too many loses its last cells where the guide is shown. The
// tests above compare the code blocks of the guide only; this one reads its
// tables.
func TestTablesOfTheGuideAndTheReadmeKeepEveryCell(t *testing.T) {
	for _, path := range []string{definitionGuide, filepath.Join(repositoryRoot, "README.md")} {
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		cells, tables := 0, 0 // cells is the number of cells of the table the walk is in, or 0
		for number, line := range strings.Split(string(text), "\n") {
			if !strings.HasPrefix(line, "|") {
				cells = 0
				continue
			}
			// A "\|" is a pipe that ends no cell.
			found := strings.Count(strings.ReplaceAll(line, `\|`, ""), "|") - 1
			if cells == 0 {
				cells = found
				tables++
			}
			if found != cells {
				t.Errorf("%s:%d: the row has %d cells, the head of its table has %d; write a \"|\" inside a cell as \"\\|\":\n%s", path, number+1, found, cells, line)
			}
		}
		if tables == 0 {
			t.Errorf("%s: found no table; the walk no longer sees them", path)
		}
	}
}
