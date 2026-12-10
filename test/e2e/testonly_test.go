package e2e

import (
	"bytes"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// forTestsOnly are the packages that must not be part of the program. The
// fake backend isolates nothing. The contract suite and Go's testing
// package, which the suite imports, are made for test programs.
var forTestsOnly = []string{
	"testing",
	"github.com/grauzone-labs/prompt-jail/internal/backend/fake",
	"github.com/grauzone-labs/prompt-jail/internal/backend/backendtest",
}

// targets are what the program is built for: the operating systems that
// the workstations of the three backends run, Linux and Windows, each on
// the two processor architectures that the concept document names. A file
// that is built for one target only is seen only when that target is asked
// for, so a file for any other target is not seen here. Neither is a file
// that is built only with a build tag of its own.
var targets = []struct{ os, arch string }{
	{"linux", "amd64"},
	{"linux", "arm64"},
	{"windows", "amd64"},
	{"windows", "arm64"},
}

func TestProgramContainsNoCodeThatIsForTestsOnly(t *testing.T) {
	if err := watchSources(); err != nil {
		t.Fatal(err)
	}
	for _, target := range targets {
		t.Run(target.os+" on "+target.arch, func(t *testing.T) {
			packages := packagesOfTheProgram(t, repositoryRoot, target.os, target.arch)

			for _, pkg := range forTestsOnly {
				if slices.Contains(packages, pkg) {
					t.Errorf("the program is built with the package %s, which is for tests only", pkg)
				}
			}
		})
	}
}

// packagesOfTheProgram returns every package that the programs below
// root/cmd are built from for an operating system and a processor
// architecture, the packages of Go itself and of libraries included.
func packagesOfTheProgram(t *testing.T, root, goos, goarch string) []string {
	t.Helper()
	list := exec.Command("go", "list", "-deps", "./cmd/...")
	list.Dir = root
	list.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch)
	var stderr bytes.Buffer
	list.Stderr = &stderr
	out, err := list.Output()
	if err != nil {
		t.Fatalf("go list -deps ./cmd/... for %s on %s: %v\n%s", goos, goarch, err, stderr.String())
	}
	packages := strings.Fields(string(out))
	if !slices.Contains(packages, "github.com/grauzone-labs/prompt-jail/internal/cli") {
		t.Fatalf("go list -deps ./cmd/... for %s on %s names %q, want the packages the program is built from", goos, goarch, packages)
	}
	return packages
}
