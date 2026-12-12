package catalogue

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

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
	revision, err := parse(document)
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := revision.Lookup(definition.KindModule, "test-module")
	if !ok {
		t.Fatal("test-module missing from catalogue")
	}
	if entry.YAML() != yaml {
		t.Fatalf("definition text changed: %q", entry.YAML())
	}
	// A fixed vector pins the entry digest format, including the empty file.
	const wantDigest = "b37b43d5e4389e3375cbe53cdb500b0f900136934aef1fd358bd452b743ac1d4"
	if got := fmt.Sprintf("%x", entry.Digest()); got != wantDigest {
		t.Errorf("entry digest = %s, want %s", got, wantDigest)
	}
	changed, err := parse(bytes.Replace(document, []byte("AP8K"), []byte("AP8L"), 1))
	if err != nil {
		t.Fatal(err)
	}
	updated, ok := changed.Lookup(definition.KindModule, "test-module")
	if !ok || updated.Digest() == entry.Digest() || updated.YAML() != entry.YAML() {
		t.Fatal("changing only a file must change the entry digest and preserve the YAML")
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

func TestCatalogueEntryProtectsParsedDefinition(t *testing.T) {
	const yaml = `schema: 1
kind: module
name: test
version: '1'
description: Test module
steps:
  - packages: [{name: jq, version: '1.7'}]
  - files: [{from: config, to: /etc/config}]
services:
  - name: docs
    command: [/usr/bin/docs]
    user: agent
hosts:
  runtime: [docs.example.com]
`
	document, err := json.Marshal(map[string]any{
		"schema": 1, "version": 1,
		"definitions": []any{map[string]any{
			"yaml": yaml, "files": map[string]string{"config": "AA=="},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	revision, err := parse(document)
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := revision.Lookup(definition.KindModule, "test")
	if !ok {
		t.Fatal("module missing")
	}
	want, err := definition.Parse([]byte(entry.YAML()))
	if err != nil {
		t.Fatal(err)
	}
	edited := entry.Definition()
	edited.Name = "changed"
	edited.Steps[0].(definition.PackagesStep).Packages[0].Name = "changed"
	edited.Steps[1].(definition.FilesStep).Files[0].From = "changed"
	edited.Steps[0] = nil
	edited.Services[0].Command[0] = "changed"
	edited.Services[0].Name = "changed"
	if got := entry.Definition(); !reflect.DeepEqual(got, want) {
		t.Fatalf("definition after editing the copy = %#v, want %#v", got, want)
	}
}

type catalogueRoundTrip func(*http.Request) (*http.Response, error)

func (f catalogueRoundTrip) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func testClient(serverURL string, transport http.RoundTripper) client {
	return client{serverURL: serverURL, publicKey: sourcePublicKey, baseline: baseline, transport: transport}
}

func TestCatalogueRejectsInvalidBuildSettingsEvenOffline(t *testing.T) {
	for _, tc := range []struct {
		serverURL string
		key       string
		want      string
	}{
		{"", sourcePublicKey, "catalogue server URL"},
		{"https://catalogue.invalid/", "", "public key"},
		{"http://catalogue.invalid/", sourcePublicKey, "catalogue server URL"},
		{"https://user@catalogue.invalid/", sourcePublicKey, "catalogue server URL"},
		{"https://catalogue.invalid/#fragment", sourcePublicKey, "catalogue server URL"},
	} {
		c := client{serverURL: tc.serverURL, publicKey: tc.key, baseline: baseline, offline: true}
		if _, err := c.load(t.Context()); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("load with URL %q returned %v, want an error about %s", tc.serverURL, err, tc.want)
		}
	}
}

func TestCatalogueCancellationDoesNotSuggestRetry(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := testClient("https://catalogue.invalid/", catalogueRoundTrip(func(req *http.Request) (*http.Response, error) {
		cancel()
		return nil, ctx.Err()
	}))
	if _, err := c.load(ctx); err != context.Canceled {
		t.Fatalf("got %v, want plain cancellation", err)
	}
}

func TestCatalogueConnectionClosedBeforeHeaders(t *testing.T) {
	c := testClient("https://catalogue.invalid/", catalogueRoundTrip(func(req *http.Request) (*http.Response, error) {
		return nil, io.EOF
	}))
	if _, err := c.load(t.Context()); !errors.Is(err, ErrConnection) || !strings.Contains(err.Error(), "before the server replied") {
		t.Fatalf("got %v, want a failed connection without fallback", err)
	}
}

func TestCatalogueDNSFailure(t *testing.T) {
	c := testClient("https://catalogue.invalid/", catalogueRoundTrip(func(req *http.Request) (*http.Response, error) {
		return nil, &net.DNSError{Err: "no such host", Name: req.URL.Hostname()}
	}))
	revision, err := c.load(t.Context())
	if err != nil || revision.Source() != Fallback {
		t.Fatalf("got source %q, error %v, want the baseline", revision.Source(), err)
	}
}

// stalledBody blocks until the HTTP client's deadline cancels the request.
type stalledBody struct{ ctx context.Context }

func (b stalledBody) Read([]byte) (int, error) {
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

// slowBody delivers the document after the header deadline but before
// the overall deadline. The simulated clock avoids a real wait.
type slowBody struct {
	ctx    context.Context
	reader io.Reader
}

func (b *slowBody) Read(buf []byte) (int, error) {
	if b.reader == nil {
		select {
		case <-time.After(12 * time.Second):
			b.reader = bytes.NewReader(baseline)
		case <-b.ctx.Done():
			return 0, b.ctx.Err()
		}
	}
	return b.reader.Read(buf)
}

func TestCatalogueSlowBody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := testClient("https://catalogue.invalid/", catalogueRoundTrip(func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(&slowBody{ctx: req.Context()})}, nil
		}))
		revision, err := c.load(t.Context())
		if err != nil || revision.Source() != Remote {
			t.Fatalf("got source %q, error %v, want the verified download", revision.Source(), err)
		}
	})
}

func TestCatalogueRequestDeadline(t *testing.T) {
	for _, phase := range []string{"before headers", "during body"} {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := testClient("https://catalogue.invalid/", catalogueRoundTrip(func(req *http.Request) (*http.Response, error) {
					if phase == "before headers" {
						<-req.Context().Done()
						return nil, req.Context().Err()
					}
					body := io.MultiReader(strings.NewReader("{"), stalledBody{req.Context()})
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(body)}, nil
				}))
				start := time.Now()
				revision, err := c.load(t.Context())
				want := time.Minute
				if phase == "before headers" {
					want = 5 * time.Second
				}
				if elapsed := time.Since(start); elapsed != want {
					t.Fatalf("deadline after %v, want %v", elapsed, want)
				}
				if phase == "before headers" {
					if err != nil || revision.Source() != Fallback {
						t.Fatalf("got source %q, error %v, want the baseline", revision.Source(), err)
					}
				} else if err == nil || !strings.Contains(err.Error(), "complete catalogue response") {
					t.Fatalf("got %v, want an incomplete response error", err)
				}
			})
		})
	}
}

func TestCatalogueFallsBackOnlyOnServerErrors(t *testing.T) {
	for _, status := range []int{302, 401, 403, 404, 429, 500, 502, 503, 504} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if status == http.StatusFound {
					w.Header().Set("Location", "/elsewhere")
				}
				w.WriteHeader(status)
			}))
			t.Cleanup(server.Close)
			c := testClient(server.URL, server.Client().Transport)
			revision, err := c.load(t.Context())
			if status >= 500 {
				if err != nil || revision.Source() != Fallback {
					t.Fatalf("HTTP %d: source %q, error %v, want the baseline", status, revision.Source(), err)
				}
			} else if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("HTTP %d", status)) {
				t.Fatalf("got %v, want HTTP %d error", err, status)
			}
		})
	}
}

func TestCatalogueFallsBackOnProxyOutagesButRejectsDenials(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		offline bool
	}{
		{"unreachable proxy", 0, true},
		{"bad gateway", http.StatusBadGateway, true},
		{"unavailable", http.StatusServiceUnavailable, true},
		{"gateway timeout", http.StatusGatewayTimeout, true},
		{"access denied", http.StatusForbidden, false},
		{"authentication required", http.StatusProxyAuthRequired, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
			}))
			t.Cleanup(proxy.Close)
			proxyURL, err := url.Parse(proxy.URL)
			if err != nil {
				t.Fatal(err)
			}
			if tc.status == 0 {
				proxy.Close()
			}
			// Force even the loopback destination through a local proxy.
			transport := newTransport()
			transport.Proxy = http.ProxyURL(proxyURL)
			c := testClient("https://127.0.0.1/catalogue", transport)
			revision, err := c.load(t.Context())
			if !tc.offline {
				if err == nil {
					t.Fatal("proxy denial was treated as offline")
				}
				return
			}
			if err != nil || revision.Source() != Fallback {
				t.Fatalf("got source %q, error %v, want the baseline", revision.Source(), err)
			}
		})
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
			if _, err := parse([]byte(tc.document)); err == nil || !strings.Contains(err.Error(), tc.want) {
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
