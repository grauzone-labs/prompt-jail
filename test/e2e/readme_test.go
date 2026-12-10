package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The README shows what "backend list" prints. This test keeps it true.
func TestReadmeShowsWhatBackendListPrints(t *testing.T) {
	if err := watchSources(); err != nil {
		t.Fatal(err)
	}
	readme, err := os.ReadFile(filepath.Join(repositoryRoot, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "$ prompt-jail backend list\n" + backendListText + "```\n"; !strings.Contains(string(readme), want) {
		t.Errorf("README.md does not show what backend list prints, want it to contain:\n%s", want)
	}
}
