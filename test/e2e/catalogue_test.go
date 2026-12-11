package e2e

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCatalogueListsEmbeddedBaseline(t *testing.T) {
	for _, tc := range catalogueListCommands {
		out := promptJail(t, tc.args...)
		want := `{"source":"embedded","catalogue_version":1,"` + tc.key + `":[]}` + "\n"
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

func TestCatalogueListsVerifiedDefinitions(t *testing.T) {
	fixture := newCatalogueFixture(t)
	fixture.serveSigned(t, fixture.document, fixture.document, fixture.key)
	wantItems := []string{
		`[{"name":"test-agent","version":"2.4","description":"An agent in the catalogue fixture"}]`,
		`[{"name":"test-module","version":"1.0","description":"A module in the catalogue fixture"}]`,
	}
	for i, tc := range catalogueListCommands {
		out := fixture.run(t, tc.args...)
		want := `{"source":"remote","catalogue_version":2,"` + tc.key + `":` + wantItems[i] + "}\n"
		if out.exitCode != 0 || out.stderr != "" || out.stdout != want {
			t.Errorf("prompt-jail %q = %v, want %q", tc.args, out, want)
		}
	}
}

type catalogueFixture struct {
	key      *ecdsa.PrivateKey
	document []byte
	response atomic.Pointer[[]byte]
	buildDir string
	server   *httptest.Server
}

func newCatalogueFixture(t *testing.T) *catalogueFixture {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the configured CLI fixture uses SSL_CERT_FILE to trust its loopback HTTPS certificate")
	}
	fixture := &catalogueFixture{
		key: fixtureSigningKey(t),
		document: []byte(`{"schema":1,"version":2,"definitions":[` +
			`{"yaml":"schema: 1\nkind: tool\nname: test-tool\nversion: '1.0'\ndescription: A tool in the catalogue fixture\n"},` +
			`{"yaml":"schema: 1\nkind: module\nname: test-module\nversion: '1.0'\ndescription: A module in the catalogue fixture\n` +
			`steps:\n  - npm:\n      package: typescript\n      version: '5.6.2'\n      lockfile: package-lock.json\n` +
			`  - pip:\n      package: ruff\n      version: '0.6.9'\n      lockfile: requirements.txt\n` +
			`  - files:\n      - from: files/example.conf\n        to: /etc/example.conf\n",` +
			`"files":{"package-lock.json":"e30K","requirements.txt":"cnVmZj09MC42LjkK","files/example.conf":"AAEC"}},` +
			`{"yaml":"schema: 1\nkind: agent\nname: test-agent\nversion: '2.4'\ndescription: An agent in the catalogue fixture\n"}]}`),
	}
	fixture.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := fixture.response.Load()
		if r.URL.Path != "/catalogue.json" || body == nil {
			http.NotFound(w, r)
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
	t.Setenv("SSL_CERT_FILE", certPath)
	t.Setenv("SSL_CERT_DIR", t.TempDir())
	t.Setenv("GOPROXY", "off")

	publicKey, err := x509.MarshalPKIXPublicKey(&fixture.key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	const pkg = "github.com/grauzone-labs/prompt-jail/internal/catalogue."
	flags := "-X " + pkg + "releaseURL=" + fixture.server.URL + "/catalogue.json" +
		" -X " + pkg + "releasePublicKey=" + base64.StdEncoding.EncodeToString(publicKey)
	fixture.buildDir = t.TempDir()
	if err := buildPrograms(fixture.buildDir, nil, "-ldflags", flags); err != nil {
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

func (f *catalogueFixture) serveSigned(t *testing.T, document, signed []byte, key *ecdsa.PrivateKey) {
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
	f.response.Store(&body)
}

func (f *catalogueFixture) run(t *testing.T, args ...string) invocation {
	t.Helper()
	return run(t, f.buildDir, "prompt-jail", args...)
}

func TestCatalogueRejectsTampering(t *testing.T) {
	fixture := newCatalogueFixture(t)
	cases := []struct {
		name     string
		document []byte
		signer   *ecdsa.PrivateKey
	}{
		{"catalogue version changed", []byte(strings.Replace(string(fixture.document), `"version":2`, `"version":9`, 1)), fixture.key},
		{"definition changed", []byte(strings.Replace(string(fixture.document), "test-module", "other-module", 1)), fixture.key},
		{"npm lockfile changed", []byte(strings.Replace(string(fixture.document), `"e30K"`, `"W10K"`, 1)), fixture.key},
		{"pip lockfile changed", []byte(strings.Replace(string(fixture.document), `"cnVmZj09MC42LjkK"`, `"W10K"`, 1)), fixture.key},
		{"files source changed", []byte(strings.Replace(string(fixture.document), `"AAEC"`, `"AAED"`, 1)), fixture.key},
		{"signed by a different key", fixture.document, fixtureSigningKey(t)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture.serveSigned(t, tc.document, fixture.document, tc.signer)
			out := fixture.run(t, "module", "list", "--output", "json")
			if out.exitCode != 1 || out.stdout != "" || !strings.Contains(out.stderr, "catalogue signature") {
				t.Errorf("tampered catalogue = %v, want signature error and no results", out)
			}
		})
	}
}

func TestCatalogueUsesEmbeddedBaselineWhenOffline(t *testing.T) {
	fixture := newCatalogueFixture(t)
	fixture.server.Close()
	for _, tc := range catalogueListCommands {
		out := fixture.run(t, tc.args...)
		want := `{"source":"embedded","catalogue_version":1,"` + tc.key + `":[]}` + "\n"
		if out.exitCode != 0 || out.stderr != "" || out.stdout != want {
			t.Errorf("offline prompt-jail %q = %v, want %q", tc.args, out, want)
		}
	}
}

func TestCatalogueRejectsInvalidResponses(t *testing.T) {
	fixture := newCatalogueFixture(t)
	for _, tc := range []struct {
		name  string
		serve func(t *testing.T)
		want  string
	}{
		{"HTTP error", func(t *testing.T) {
			fixture.response.Store(nil)
		}, "HTTP 404"},
		{"missing signature", func(t *testing.T) {
			body := []byte(`{"catalogue":"e30="}`)
			fixture.response.Store(&body)
		}, "catalogue signature"},
		{"invalid signed definition", func(t *testing.T) {
			data := []byte(`{"schema":1,"version":2,"definitions":[{"yaml":"not-a-definition"}]}`)
			fixture.serveSigned(t, data, data, fixture.key)
		}, "catalogue definition 1 is invalid"},
		{"missing signed companion file", func(t *testing.T) {
			data := []byte(strings.Replace(string(fixture.document), `"requirements.txt":"cnVmZj09MC42LjkK",`, "", 1))
			fixture.serveSigned(t, data, data, fixture.key)
		}, `is missing "requirements.txt"`},
		{"invalid signed revision", func(t *testing.T) {
			data := []byte(`{"schema":1,"version":0,"definitions":[]}`)
			fixture.serveSigned(t, data, data, fixture.key)
		}, "positive version"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.serve(t)
			out := fixture.run(t, "module", "list", "--output", "json")
			if out.exitCode != 1 || out.stdout != "" || !strings.Contains(out.stderr, tc.want) {
				t.Errorf("catalogue response = %v, want failure containing %q and no results", out, tc.want)
			}
		})
	}
}
