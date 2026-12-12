package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// Keep the command under test in code so editing Markdown alone cannot
// cause the test suite to run new shell commands.
const publicationCheck = `(
  set -eo pipefail
  checksum=$(sha256sum < "${catalogue_dir:?}/document.json")
  bin/prompt-jail module list --output json |
    jq -e --arg expected "${checksum%% *}" --slurpfile doc "$catalogue_dir/document.json" '
      if .source == "remote" and .fallback == false
         and .catalogue_version == $doc[0].version and .catalogue_sha256 == $expected
      then true
      else error("unexpected catalogue " + ({source, fallback, catalogue_version, catalogue_sha256} | tojson))
      end'
)
`

func TestCatalogueGuideShowsPublicationCheck(t *testing.T) {
	blocks := guideBlocks(t, filepath.Join(repositoryRoot, "docs", "catalogue-build.md"), "bash")
	if !slices.Contains(blocks, publicationCheck) {
		t.Error("catalogue-build.md must show the tested publication check")
	}
}

func TestCataloguePublicationRequiresExactDownload(t *testing.T) {
	const requirePublication = "PROMPT_JAIL_TEST_REQUIRE_PUBLICATION"
	required := os.Getenv(requirePublication) != ""
	if runtime.GOOS != "linux" {
		if required {
			t.Fatal("the catalogue publication check requires Linux")
		}
		t.Skip("the publication instructions target Linux")
	}
	ci := os.Getenv("GITHUB_ACTIONS") == "true" || os.Getenv("CI") == "true"
	for _, tool := range []string{"bash", "sha256sum", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			if required || ci {
				t.Fatalf("the catalogue publication check needs %s: %v", tool, err)
			}
			t.Skipf("publication check skipped: install %s and rerun with %s=1", tool, requirePublication)
		}
	}
	if err := watchSources(); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	fixture := newCatalogueFixture(t, []byte(`{"purpose":"prompt-jail/catalogue","schema":1,"version":2,"definitions":[]}`))
	if err := os.Symlink(fixture.buildDir, filepath.Join(work, "bin")); err != nil {
		t.Fatal(err)
	}

	check := func(t *testing.T, intended []byte, wantFailure string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(work, "document.json"), intended, 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", "-c", publicationCheck)
		cmd.Dir = work
		// Trust only the fixture's test certificate, as in buildCatalogueCLI.
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"catalogue_dir=" + work,
			"GODEBUG=x509usefallbackroots=1",
			"PROMPT_JAIL_TEST_CA=" + os.Getenv("PROMPT_JAIL_TEST_CA"),
		}
		out, err := cmd.CombinedOutput()
		if wantFailure == "" {
			if err != nil || strings.TrimSpace(string(out)) != "true" {
				t.Fatalf("publication check = %q, %v, want success", out, err)
			}
		} else if err == nil || !strings.Contains(string(out), wantFailure) {
			t.Fatalf("publication check = %q, %v, want failure showing %q", out, err, wantFailure)
		}
	}

	t.Run("intended revision", func(t *testing.T) {
		body := signedResponse(t, fixture.document, fixture.document, fixture.key)
		fixture.response.Store(&body)
		check(t, fixture.document, "")
	})
	t.Run("same version with different signed bytes", func(t *testing.T) {
		other := append([]byte(" "), fixture.document...)
		body := signedResponse(t, other, other, fixture.key)
		fixture.response.Store(&body)
		check(t, fixture.document, documentSHA256(other))
	})
	// Close the server last. Even an exact digest match must fail on fallback.
	t.Run("fallback to intended revision", func(t *testing.T) {
		fixture.server.Close()
		check(t, fixture.embedded, `"fallback":true`)
	})
}
