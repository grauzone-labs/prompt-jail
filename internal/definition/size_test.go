package definition

import (
	"strings"
	"testing"
	"time"
)

// MaxSize bounds the work that a file can ask for only if the work grows
// no faster than the file. This test does not measure how the work grows:
// it reads files of the largest size and holds the time against a bound.
// Each file puts as much as it can on one line or into one value. Read with
// a cost that grew with the line for every value on it, the first of them
// took many minutes; the bound leaves room for a slow machine and none for
// that.
func TestLargestFilesAreReadWithinTheBound(t *testing.T) {
	const bound = 20 * time.Second
	fill := func(start, repeated, end string) string {
		return start + strings.Repeat(repeated, (MaxSize-len(start)-len(end))/len(repeated)) + end
	}
	for name, source := range map[string]string{
		"hosts on one line":              fill(minimal+"hosts: {build: [", "a.io,", "a.io]}\n"),
		"hosts with tags on one line":    fill(minimal+"hosts: {build: [", "! a.io,", "a.io]}\n"),
		"unknown fields on one line":     fill("{schema: 1, ", "x: 1, ", "kind: module}\n"),
		"lists inside lists on one line": minimal + "steps: " + strings.Repeat("[", 9000) + strings.Repeat("]", 9000) + "\n",
		"steps on one line":              fill(minimal+"steps: [", "{run: x},", "{run: x}]\n"),
		"steps of an unknown type":       fill(minimal+"steps:\n", "  - apt: 1\n", ""),
		"hosts on lines of their own":    fill(minimal+"hosts:\n  build:\n", "    - a.io\n", ""),
		"services of one name":           fill(minimal+"services:\n", "  - {name: a, command: [/a], user: a}\n", ""),
		"a run step of many lines":       fill(minimal+"steps:\n  - run: |\n", "      x\n", ""),
		"a run step of bad lines":        fill(minimal+"steps:\n  - run: |\n", "      x \n", ""),
		"many aliases":                   fill(minimal+"steps: &a [", "*a,", "*a]\n"),
		"one long line that is no YAML":  fill(minimal+"steps: ", "[", "\n"),
	} {
		t.Run(name, func(t *testing.T) {
			if len(source) > MaxSize {
				t.Fatalf("the file has %d bytes, more than a definition may have", len(source))
			}
			start := time.Now()

			_, _ = Parse([]byte(source))

			if took := time.Since(start); took > bound {
				t.Errorf("Parse took %v for a file of %d bytes, want less than %v", took, len(source), bound)
			} else {
				t.Logf("%v for %d bytes", took.Round(time.Millisecond), len(source))
			}
		})
	}
}
