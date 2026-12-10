package e2e

import (
	"os"
	"slices"
	"testing"
)

func TestBuildFor32BitLinuxWritesPromptJailAndGateway(t *testing.T) {
	if err := watchSources(); err != nil {
		t.Fatal(err)
	}
	for _, arch := range []string{"386", "arm"} {
		t.Run(arch, func(t *testing.T) {
			dir := t.TempDir()
			env := append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0")
			if err := buildPrograms(dir, env); err != nil {
				t.Fatal(err)
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, entry := range entries {
				names = append(names, entry.Name())
			}
			if want := []string{"prompt-jail", "prompt-jail-gateway"}; !slices.Equal(names, want) {
				t.Errorf("build wrote %v, want %v", names, want)
			}
		})
	}
}
