package e2e

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/json/jsontext"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func catalogueExamples(t *testing.T) (output, document string) {
	t.Helper()
	blocks := guideBlocks(t, filepath.Join(repositoryRoot, "docs", "catalogue.md"), "json")
	if len(blocks) != 2 {
		t.Fatalf("got %d JSON examples, want the list output and catalogue document", len(blocks))
	}
	return blocks[0], blocks[1]
}

func TestCatalogueGuideMatchesJSONOutput(t *testing.T) {
	output, _ := catalogueExamples(t)
	got := promptJail(t, "module", "list", "--offline", "--output", "json")
	printed, shown := jsontext.Value(got.stdout), jsontext.Value(output)
	if err := shown.Canonicalize(); err != nil {
		t.Fatalf("invalid JSON in the catalogue guide: %v", err)
	}
	if got.exitCode != 0 || got.stderr != "" || printed.Canonicalize() != nil || printed.String() != shown.String() {
		t.Errorf("prompt-jail module list --offline --output json = %v, guide shows %q", got, output)
	}
}

func TestCatalogueHelpShowsOfflineExamples(t *testing.T) {
	for _, command := range []string{"agent list --available", "module list"} {
		got := helpOf(t, strings.Fields(command))
		example := "prompt-jail " + command + " --offline"
		if got.exitCode != 0 || got.stderr != "" || !strings.Contains(got.stdout, example) {
			t.Errorf("help for %q = %v, want example %q", command, got, example)
		}
		if !strings.Contains(got.stdout, "no catalogue server configured") {
			t.Errorf("help for %q does not explain how to recognise a source build", command)
		}
		if !strings.Contains(got.stdout, "docs/catalogue.md#troubleshooting-downloads") {
			t.Errorf("help for %q omits the catalogue troubleshooting guide", command)
		}
	}
}

func TestCatalogueExplainsEmptySourceBuild(t *testing.T) {
	for _, args := range [][]string{{"module", "list"}, {"agent", "list", "--available"}} {
		out := promptJail(t, args...)
		if out.exitCode != 0 || out.stderr != "" || !strings.Contains(out.stdout, "embedded baseline, no catalogue server configured") {
			t.Errorf("prompt-jail %q = %v, want an explanation of the empty baseline", args, out)
		}
	}
}

func TestCatalogueListsEmbeddedBaseline(t *testing.T) {
	for _, tc := range catalogueListCommands {
		out := promptJail(t, tc.args...)
		want := `{"source":"embedded","catalogue_version":1,"server_configured":false,"fallback":false,"` + tc.key + `":[]}` + "\n"
		if out.exitCode != 0 || out.stderr != "" || out.stdout != want {
			t.Errorf("prompt-jail %q = %v, want %q", tc.args, out, want)
		}
	}
}

var catalogueListCommands = []struct {
	args []string
	key  string
}{
	{[]string{"agent", "list", "--available", "--output", "json"}, "agents"},
	{[]string{"module", "list", "--output", "json"}, "modules"},
}

func TestAgentListRequiresAvailable(t *testing.T) {
	const message = `agent list requires --available. Run "prompt-jail agent list --available" to see the catalogue.`
	for _, args := range [][]string{{"agent", "list"}, {"agent", "list", "--available=false"}} {
		out := promptJail(t, args...)
		if out.exitCode != 2 || out.stdout != "" || !strings.Contains(out.stderr, message) {
			t.Errorf("prompt-jail %q = %v, want usage error about --available", args, out)
		}
	}
}

func TestCatalogueBuildGuideVerifiesOffline(t *testing.T) {
	_, document := catalogueExamples(t)
	fixture := newCatalogueFixture(t, []byte(document))
	out := run(t, fixture.buildDir, "prompt-jail", "module", "list", "--offline")
	if out.exitCode != 0 || out.stderr != "" {
		t.Errorf("signed example from the catalogue build guide = %v", out)
	}
}

func TestConfiguredCatalogueListsOnlyVerifiedDefinitions(t *testing.T) {
	embedded := []byte(`{"purpose":"prompt-jail/catalogue","schema":1,"version":2,"definitions":[` +
		`{"yaml":"schema: 1\nkind: module\nname: offline-module\nversion: '1'\ndescription: Offline module\n"},` +
		`{"yaml":"schema: 1\nkind: agent\nname: offline-agent\nversion: '1'\ndescription: Offline agent\n"}]}`)
	fixture := newCatalogueFixture(t, embedded)
	t.Run("verified definitions", fixture.listVerified)
	t.Run("explicit offline", func(t *testing.T) {
		before := fixture.requests.Load()
		fixture.checkBaseline(t, "--offline")
		if fixture.requests.Load() != before {
			t.Error("--offline contacted the server")
		}
	})
	t.Run("same version and document", func(t *testing.T) {
		body := signedResponse(t, embedded, embedded, fixture.key)
		fixture.response.Store(&body)
		out := run(t, fixture.buildDir, "prompt-jail", "module", "list")
		if out.exitCode != 0 || !strings.Contains(out.stdout, "Catalogue version 2 (verified download from the catalogue server)") {
			t.Fatalf("new signature on the same document = %v, want remote version 2", out)
		}
	})
	t.Run("reject tampering", fixture.rejectTampering)
	t.Run("reject invalid responses", fixture.rejectInvalidResponses)
	t.Run("reject untrusted TLS", func(t *testing.T) {
		t.Setenv("PROMPT_JAIL_TEST_CA", "")
		out := run(t, fixture.buildDir, "prompt-jail", "module", "list")
		if out.exitCode != 1 || out.stdout != "" || !strings.Contains(out.stderr, "certificate") ||
			!strings.Contains(out.stderr, "sign in") ||
			!strings.Contains(out.stderr, "--offline") {
			t.Fatalf("untrusted server = %v, want a certificate error and offline instructions", out)
		}
		fixture.checkBaseline(t, "--offline")
	})
	// Run this last because it closes the shared loopback server.
	t.Run("fallback", func(t *testing.T) {
		fixture.server.Close()
		fixture.checkBaseline(t)
	})
}

func (fixture *catalogueFixture) listVerified(t *testing.T) {
	body := signedResponse(t, fixture.document, fixture.document, fixture.key)
	fixture.response.Store(&body)
	text := run(t, fixture.buildDir, "prompt-jail", "agent", "list", "--available", "--dry-run")
	t.Log(strings.TrimSpace(text.stdout))
	want := "Catalogue version 3 (verified download from the catalogue server)\n\n" +
		"NAME        VERSION  DESCRIPTION\n" +
		"test-agent  2.4      An agent in the catalogue fixture\n"
	if text.exitCode != 0 || text.stderr != "" || text.stdout != want {
		t.Errorf("agent list --available --dry-run = %v, want %q", text, want)
	}
	wantItems := []string{
		`[{"name":"test-agent","version":"2.4","description":"An agent in the catalogue fixture"}]`,
		`[{"name":"alpha","version":"2","description":"First module"},` +
			`{"name":"test-module","version":"1.0","description":"A module in the catalogue fixture"}]`,
	}
	for i, tc := range catalogueListCommands {
		out := run(t, fixture.buildDir, "prompt-jail", tc.args...)
		want := `{"source":"remote","catalogue_version":3,"server_configured":true,"fallback":false,"` + tc.key + `":` + wantItems[i] + "}\n"
		if out.exitCode != 0 || out.stderr != "" || out.stdout != want {
			t.Errorf("prompt-jail %q = %v, want %q", tc.args, out, want)
		}
	}
}

type catalogueFixture struct {
	key      *ecdsa.PrivateKey
	document []byte
	response atomic.Pointer[[]byte]
	requests atomic.Int32
	buildDir string
	server   *httptest.Server
}

// Tests using this fixture call run with its configured binary because
// promptJail uses the source baseline and has no catalogue server.
func newCatalogueFixture(t *testing.T, embedded []byte) *catalogueFixture {
	t.Helper()
	fixture := &catalogueFixture{
		key: fixtureSigningKey(t),
		document: []byte(`{"purpose":"prompt-jail/catalogue","schema":1,"version":3,"definitions":[` +
			`{"yaml":"schema: 1\nkind: tool\nname: test-tool\nversion: '1.0'\ndescription: A tool in the catalogue fixture\n"},` +
			`{"yaml":"schema: 1\nkind: module\nname: test-module\nversion: '1.0'\ndescription: A module in the catalogue fixture\n` +
			`steps:\n  - npm:\n      package: typescript\n      version: '5.6.2'\n      lockfile: package-lock.json\n` +
			`  - pip:\n      package: ruff\n      version: '0.6.9'\n      lockfile: requirements.txt\n` +
			`  - files:\n      - from: files/example.conf\n        to: /etc/example.conf\n",` +
			`"files":{"package-lock.json":"e30K","requirements.txt":"cnVmZj09MC42LjkK","files/example.conf":"AAEC"}},` +
			`{"yaml":"schema: 1\nkind: agent\nname: test-agent\nversion: '2.4'\ndescription: An agent in the catalogue fixture\n"},` +
			`{"yaml":"schema: 1\nkind: module\nname: alpha\nversion: '2'\ndescription: First module\n"}]}`),
	}
	fixture.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fixture.requests.Add(1)
		body := fixture.response.Load()
		if r.URL.Path != "/catalogue.json" {
			http.NotFound(w, r)
			return
		}
		if body == nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write(*body)
	}))
	t.Cleanup(fixture.server.Close)

	certPath := filepath.Join(t.TempDir(), "loopback.pem")
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: fixture.server.Certificate().Raw})
	if err := os.WriteFile(certPath, cert, 0o600); err != nil {
		t.Fatal(err)
	}
	// Windows uses its own certificate store and ignores SSL_CERT_FILE.
	// Force the temporary CLI to use only the test roots on every platform.
	t.Setenv("GODEBUG", os.Getenv("GODEBUG")+",x509usefallbackroots=1")
	t.Setenv("PROMPT_JAIL_TEST_CA", certPath)
	t.Setenv("GOPROXY", "off")

	publicKey, err := x509.MarshalPKIXPublicKey(&fixture.key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	settings, err := json.Marshal(map[string]string{
		"url":        fixture.server.URL + "/catalogue.json",
		"public_key": base64.StdEncoding.EncodeToString(publicKey),
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	server := filepath.Join(dir, "server.json")
	if err := os.WriteFile(server, settings, 0o600); err != nil {
		t.Fatal(err)
	}
	baseline := filepath.Join(dir, "baseline.json")
	if err := os.WriteFile(baseline, signedResponse(t, embedded, embedded, fixture.key), 0o600); err != nil {
		t.Fatal(err)
	}
	roots, err := filepath.Abs(filepath.Join("testdata", "catalogue_roots.go"))
	if err != nil {
		t.Fatal(err)
	}
	overlay, err := json.Marshal(map[string]any{"Replace": map[string]string{
		"cmd/prompt-jail/catalogue_roots.go": roots,
		"internal/catalogue/baseline.json":   baseline,
		"internal/catalogue/server.json":     server,
	}})
	if err != nil {
		t.Fatal(err)
	}
	overlayPath := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(overlayPath, overlay, 0o600); err != nil {
		t.Fatal(err)
	}
	fixture.buildDir = t.TempDir()
	if err := buildPrograms(fixture.buildDir, nil, "-overlay", overlayPath); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func fixtureSigningKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func signedResponse(t *testing.T, document, signed []byte, key *ecdsa.PrivateKey) []byte {
	t.Helper()
	digest := sha256.Sum256(signed)
	signature, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{
		"catalogue": document,
		"bundle": map[string]any{
			"mediaType":            "application/vnd.dev.sigstore.bundle.v0.3+json",
			"verificationMaterial": map[string]any{"publicKey": map[string]any{}},
			"messageSignature": map[string]any{
				"messageDigest": map[string]any{"algorithm": "SHA2_256", "digest": digest[:]},
				"signature":     signature,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// changeDocument changes exactly one part of the signed fixture. Fail at
// setup if the document no longer contains the expected value exactly once.
func (fixture *catalogueFixture) changeDocument(t *testing.T, old, replacement string) string {
	t.Helper()
	document := string(fixture.document)
	if count := strings.Count(document, old); count != 1 {
		t.Fatalf("found %q %d times in the catalogue fixture, want once", old, count)
	}
	return strings.Replace(document, old, replacement, 1)
}

func (fixture *catalogueFixture) rejectTampering(t *testing.T) {
	cases := []struct {
		name     string
		document []byte
		signer   *ecdsa.PrivateKey
	}{
		{"purpose changed", []byte(fixture.changeDocument(t, "prompt-jail/catalogue", "other")), fixture.key},
		{"catalogue version changed", []byte(fixture.changeDocument(t, `"version":3`, `"version":9`)), fixture.key},
		{"definition changed", []byte(fixture.changeDocument(t, "test-module", "other-module")), fixture.key},
		{"npm lockfile changed", []byte(fixture.changeDocument(t, `"e30K"`, `"W10K"`)), fixture.key},
		{"pip lockfile changed", []byte(fixture.changeDocument(t, `"cnVmZj09MC42LjkK"`, `"W10K"`)), fixture.key},
		{"files source changed", []byte(fixture.changeDocument(t, `"AAEC"`, `"AAED"`)), fixture.key},
		{"signed by a different key", fixture.document, fixtureSigningKey(t)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := signedResponse(t, tc.document, fixture.document, tc.signer)
			fixture.response.Store(&body)
			out := run(t, fixture.buildDir, "prompt-jail", "module", "list", "--output", "json")
			if out.exitCode != 1 || out.stdout != "" || !strings.Contains(out.stderr, "catalogue signature rejected") ||
				!strings.Contains(out.stderr, "catalogue download") || !strings.Contains(out.stderr, "--offline") {
				t.Errorf("tampered catalogue = %v, want signature error and no results", out)
			}
		})
	}
}

func (fixture *catalogueFixture) checkBaseline(t *testing.T, flags ...string) {
	t.Helper()
	var warning string
	if len(flags) == 0 {
		warning = "prompt-jail: warning: could not connect to the catalogue server or proxy. Using the embedded baseline, which may be out of date.\n"
	}
	wantItems := []string{
		`[{"name":"offline-agent","version":"1","description":"Offline agent"}]`,
		`[{"name":"offline-module","version":"1","description":"Offline module"}]`,
	}
	for i, tc := range catalogueListCommands {
		out := run(t, fixture.buildDir, "prompt-jail", append(tc.args, flags...)...)
		t.Log(strings.TrimSpace(out.stderr + out.stdout))
		want := `{"source":"embedded","catalogue_version":2,"server_configured":true,"fallback":` + strconv.FormatBool(len(flags) == 0) + `,"` + tc.key + `":` + wantItems[i] + "}\n"
		if out.exitCode != 0 || out.stderr != warning || out.stdout != want {
			t.Errorf("offline prompt-jail %q = %v, want %q and stderr %q", tc.args, out, want, warning)
		}
	}
}

func (fixture *catalogueFixture) rejectInvalidResponses(t *testing.T) {
	signed := func(document string) []byte {
		data := []byte(document)
		return signedResponse(t, data, data, fixture.key)
	}
	for _, tc := range []struct {
		name string
		body []byte
		want string
	}{
		{"server unavailable", nil, "HTTP 503"},
		{"missing signature", []byte(`{"catalogue":"e30="}`), "catalogue signature is missing or uses an unsupported format"},
		{"missing purpose",
			signed(`{"schema":1,"version":3,"definitions":[]}`), "catalogue purpose"},
		{"different purpose",
			signed(`{"purpose":"other","schema":1,"version":3,"definitions":[]}`), "catalogue purpose"},
		{"unsupported signed schema",
			signed(`{"purpose":"prompt-jail/catalogue","schema":2,"version":3,"definitions":[]}`),
			"unsupported catalogue schema 2 (this CLI supports schema 1)"},
		{"future schema with new field before schema",
			signed(`{"extra":true,"purpose":"prompt-jail/catalogue","schema":2,"version":3,"definitions":[]}`),
			"unsupported catalogue schema 2 (this CLI supports schema 1)"},
		{"future schema with changed definitions",
			signed(`{"purpose":"prompt-jail/catalogue","schema":2,"version":3,"definitions":{}}`),
			"unsupported catalogue schema 2 (this CLI supports schema 1)"},
		{"current schema with new field",
			signed(`{"extra":true,"purpose":"prompt-jail/catalogue","schema":1,"version":3,"definitions":[]}`),
			"unknown field at byte offset"},
		{"duplicate schema",
			signed(`{"purpose":"prompt-jail/catalogue","schema":2,"schema":1,"version":3,"definitions":[]}`),
			"duplicate field at byte offset"},
		{"missing signed schema",
			signed(`{"purpose":"prompt-jail/catalogue","version":3,"definitions":[]}`), "catalogue must use schema 1"},
		{"invalid signed definition",
			signed(`{"purpose":"prompt-jail/catalogue","schema":1,"version":3,"definitions":[{"yaml":"not-a-definition"}]}`),
			"catalogue definition 1 is invalid"},
		{"multiple definition problems",
			signed(`{"purpose":"prompt-jail/catalogue","schema":1,"version":3,"definitions":[{"yaml":"schema: 1\nkind: module\nname: test\n"}]}`),
			"catalogue definition 1 is invalid (2 problems reported):\n" +
				"  line 1: a definition needs the field \"version\"\n" +
				"  line 1: a definition needs the field \"description\"\n" +
				"  Retry with --offline"},
		{"missing signed file",
			signed(fixture.changeDocument(t, `"requirements.txt":"cnVmZj09MC42LjkK",`, "")),
			`the file "requirements.txt" is missing`},
		{"unreferenced signed file",
			signed(fixture.changeDocument(t, `"files":{`, `"files":{"extra":"AA==",`)),
			`no step references the file "extra"`},
		{"conflicting signed revision",
			signed(`{"purpose":"prompt-jail/catalogue","schema":1,"version":2,"definitions":[]}`), "differs from the embedded baseline at version 2"},
		{"older signed revision",
			signed(`{"purpose":"prompt-jail/catalogue","schema":1,"version":1,"definitions":[]}`), "older than embedded version 2"},
		{"invalid signed revision",
			signed(`{"purpose":"prompt-jail/catalogue","schema":1,"version":0,"definitions":[]}`), "positive version"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.body == nil {
				fixture.response.Store(nil)
			} else {
				fixture.response.Store(&tc.body)
			}
			out := run(t, fixture.buildDir, "prompt-jail", "module", "list", "--output", "json")
			if out.exitCode != 1 || out.stdout != "" || !strings.Contains(out.stderr, tc.want) || !strings.Contains(out.stderr, "--offline") {
				t.Errorf("catalogue response = %v, want failure containing %q and --offline advice, with no results", out, tc.want)
			}
		})
	}
}
