package catalogue

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/grauzone-labs/prompt-jail/internal/definition"
)

func TestCatalogueEntryPreservesDefinitionAndCompanionBytes(t *testing.T) {
	const yaml = "schema: 1\r\nkind: module\r\nname: test-module\r\nversion: '1'\r\n" +
		"description: Test module with files\r\nsteps:\r\n  - files:\r\n" +
		"      - from: data.bin\r\n        to: /etc/data.bin\r\n" +
		"      - from: empty\r\n        to: /etc/empty\r\n"
	document, err := json.Marshal(map[string]any{
		"schema":  1,
		"version": 2,
		"definitions": []any{map[string]any{
			"yaml": yaml,
			"files": map[string]string{
				"data.bin": "AP8K",
				"empty":    "",
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	revision, err := parse(document, Embedded)
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := revision.Lookup(definition.KindModule, "test-module")
	if !ok {
		t.Fatal("test-module missing from catalogue")
	}
	if entry.YAML() != yaml || entry.YAMLDigest() != sha256.Sum256([]byte(yaml)) {
		t.Fatalf("definition text or digest changed: %q, %x", entry.YAML(), entry.YAMLDigest())
	}
	changed, err := parse(bytes.Replace(document, []byte("AP8K"), []byte("AP8L"), 1), Embedded)
	if err != nil {
		t.Fatal(err)
	}
	updated, ok := changed.Lookup(definition.KindModule, "test-module")
	if !ok || updated.Digest() == entry.Digest() || updated.YAMLDigest() != entry.YAMLDigest() {
		t.Fatal("changing only a file must change the entry digest and preserve the YAML digest")
	}
	want := []byte{0, 255, 10}
	data, ok := entry.File("data.bin")
	if !ok || !bytes.Equal(data, want) {
		t.Fatalf("data.bin = %v, %t, want %v", data, ok, want)
	}
	data[0] = 42
	if again, _ := entry.File("data.bin"); !bytes.Equal(again, want) {
		t.Errorf("writing to a returned file changed the verified copy: %v", again)
	}
	if empty, ok := entry.File("empty"); !ok || len(empty) != 0 {
		t.Errorf("empty = %v, %t, want a present file with no bytes", empty, ok)
	}
}

func TestProxyFailures(t *testing.T) {
	// Force even the loopback destination through a local proxy so the
	// behaviour is independent of the workstation's proxy settings.
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(proxy.Close)
	proxyURL, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{Proxy: http.ProxyURL(proxyURL)}
	t.Cleanup(transport.CloseIdleConnections)
	c := client{
		address:   "https://127.0.0.1/catalogue",
		publicKey: sourcePublicKey,
		baseline:  baseline,
		transport: transport,
	}
	if _, err := c.load(t.Context()); err == nil {
		t.Fatal("proxy HTTP error was treated as offline")
	}
	proxy.Close()
	revision, err := c.load(t.Context())
	if err != nil || revision.Source != Embedded {
		t.Fatalf("unreachable proxy: got source %q, error %v, want the baseline", revision.Source, err)
	}
}

func TestCatalogueRejectsAmbiguousDocuments(t *testing.T) {
	const entry = `{"yaml":"schema: 1\nkind: module\nname: test\nversion: '1'\ndescription: Test module\n"}`
	for _, tc := range []struct {
		name     string
		document string
		want     string
	}{
		{"duplicate key", `{"schema":1,"version":1,"version":2,"definitions":[]}`, "duplicate field at byte offset"},
		{"unknown field", `{"schema":1,"version":1,"definitions":[],"extra":true}`, "unknown field at byte offset"},
		{"unknown definition field", `{"schema":1,"version":1,"definitions":[{"extra":true}]}`, "unknown field at byte offset"},
		{"wrong type", `{"schema":1,"version":"one","definitions":[]}`, "invalid value at byte offset 22"},
		{"malformed JSON", `{"schema":1,]`, "invalid JSON at byte offset"},
		{"duplicate component", `{"schema":1,"version":1,"definitions":[` + entry + "," + entry + "]}", "more than once"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parse([]byte(tc.document), Remote); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error containing %q", err, tc.want)
			}
		})
	}
}

func TestCatalogueRejectsTamperedEmbeddedBaseline(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alter func(envelope, bundle map[string]any)
	}{
		{"changed catalogue", func(envelope, _ map[string]any) {
			envelope["catalogue"] = []byte(`{"schema":1,"version":100,"definitions":[]}`)
		}},
		{"certificate", func(_, bundle map[string]any) {
			bundle["verificationMaterial"].(map[string]any)["certificate"] = map[string]any{}
		}},
		{"certificate chain", func(_, bundle map[string]any) {
			bundle["verificationMaterial"].(map[string]any)["x509CertificateChain"] = map[string]any{}
		}},
		{"DSSE envelope", func(_, bundle map[string]any) {
			bundle["dsseEnvelope"] = map[string]any{}
		}},
		{"different digest", func(_, bundle map[string]any) {
			message := bundle["messageSignature"].(map[string]any)
			message["messageDigest"].(map[string]any)["digest"] = make([]byte, sha256.Size)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var envelope map[string]any
			if err := json.Unmarshal(baseline, &envelope); err != nil {
				t.Fatal(err)
			}
			tc.alter(envelope, envelope["bundle"].(map[string]any))
			body, err := json.Marshal(envelope)
			if err != nil {
				t.Fatal(err)
			}
			c := client{baseline: body}
			if _, err := c.load(t.Context()); err == nil || !strings.Contains(err.Error(), "catalogue signature") {
				t.Fatalf("changed signature material: got %v, want signature error", err)
			}
		})
	}
}
