package e2e

import (
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// prompt-jail is one program. pjail is an alias for it: a symbolic link to
// the program in the same folder, not a program of its own.

func TestPjailIsALinkToPromptJail(t *testing.T) {
	if err := watchSources(); err != nil {
		t.Fatal(err)
	}
	for _, b := range builds {
		t.Run(b.name, func(t *testing.T) {
			alias := filepath.Join(*b.folder, fileName("pjail"))
			info, err := os.Lstat(alias)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode()&fs.ModeSymlink == 0 {
				t.Fatalf("pjail is a file of its own (%v), want a symbolic link to prompt-jail", info.Mode())
			}
			target, err := os.Readlink(alias)
			if err != nil {
				t.Fatal(err)
			}
			if want := fileName("prompt-jail"); target != want {
				t.Errorf("pjail points to %q, want %q, the program in the same folder", target, want)
			}
		})
	}
}

// A package that builds a program is a package called main. None of them
// may build a program for the alias.
func TestNoProgramIsBuiltForTheAlias(t *testing.T) {
	if err := watchSources(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "list", "-f", "{{.Name}} {{.ImportPath}}", "./...")
	cmd.Dir = repositoryRoot
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}

	var programs []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if name, importPath, _ := strings.Cut(line, " "); name == "main" {
			programs = append(programs, path.Base(importPath))
		}
	}

	if slices.Contains(programs, "pjail") {
		t.Error("a package builds a program called pjail; pjail is a link to prompt-jail, not a program of its own")
	}
	if len(programs) == 0 {
		t.Errorf("go list found no package that builds a program:\n%s", out)
	}
}

// The program does not look at the name it was started by: under its alias
// it prints the same, also where it names itself.
func TestProgramBehavesTheSameUnderItsAlias(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"--help"},
		{"help", "version"},
		{"version"},
		{"version", "--output", "json"},
		{"versio"},
		{"version", "--colour"},
		{"version", "now"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			program := run(t, releaseBuild, "prompt-jail", args...)

			alias := run(t, releaseBuild, "pjail", args...)

			if alias != program {
				t.Errorf("pjail %q = %v, want what prompt-jail printed: %v", args, alias, program)
			}
		})
	}
}
