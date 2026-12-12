package catalogue

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/grauzone-labs/prompt-jail/internal/definition"
)

// The release check uses the same offline verification as a source build
// and additionally requires the server settings from the build overlay.
var requireCatalogueServer = flag.Bool("require-catalogue-server", false, "fail if the CLI has no catalogue server configured")

func TestEmbeddedCatalogueVerifiesOffline(t *testing.T) {
	revision, err := Load(t.Context(), Options{Offline: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Signed catalogue uses %d of %d bytes (%d bytes remaining)", len(baseline), maxDownload, maxDownload-len(baseline))
	if *requireCatalogueServer && revision.Source() != Offline {
		t.Fatal("release build requires a configured catalogue server")
	}
}

func TestCatalogueEntryPreservesDefinitionAndCompanionBytes(t *testing.T) {
	const yaml = "schema: 1\r\nkind: module\r\nname: test-module\r\nversion: '1'\r\n" +
		"description: Test module with files\r\nsteps:\r\n  - files:\r\n" +
		"      - from: data.bin\r\n        to: /etc/data.bin\r\n" +
		"      - from: empty\r\n        to: /etc/empty\r\n"
	document, err := json.Marshal(map[string]any{
		"purpose": "prompt-jail/catalogue",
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
		"purpose": "prompt-jail/catalogue",
		"schema":  1, "version": 1,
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
	return client{server: &server{URL: serverURL, PublicKey: sourcePublicKey}, baseline: baseline, transport: transport, options: Options{AllowFallback: true}}
}

func TestCatalogueRejectsMalformedServerSettings(t *testing.T) {
	for _, raw := range []string{
		`{`,
		`{"url":"https://catalogue.invalid","url":""}`,
		`{"url":"https://catalogue.invalid","extra":true}`,
	} {
		_, err := loadWithSettings(t.Context(), Options{Offline: true}, []byte(raw))
		if err == nil || !strings.Contains(err.Error(), "invalid embedded catalogue server settings") {
			t.Errorf("load with settings %s returned %v, want a settings error", raw, err)
		}
	}
}

func TestCatalogueDoesNotPrintUnsafeExtraFileNames(t *testing.T) {
	for _, name := range []string{"https://user:secret@example.invalid", strings.Repeat("x", 81)} {
		err := checkFiles(nil, map[string][]byte{name: {}})
		if err == nil || strings.Contains(err.Error(), name) {
			t.Errorf("unexpected diagnostic for extra file: %v", err)
		}
	}
}

func TestCatalogueRejectsInvalidBuildSettingsEvenOffline(t *testing.T) {
	for _, tc := range []struct {
		serverURL string
		key       string
		want      string
	}{
		{"", sourcePublicKey, "catalogue server URL"},
		{"https://catalogue.invalid/", "", "public key"},
		{"https://catalogue.invalid/", "!", "public key"},
		{"https://catalogue.invalid/", "AA==", "public key"},
		{"http://catalogue.invalid/", sourcePublicKey, "catalogue server URL"},
		{"https://user@catalogue.invalid/", sourcePublicKey, "catalogue server URL"},
		{"https://catalogue.invalid/#fragment", sourcePublicKey, "catalogue server URL"},
	} {
		c := client{server: &server{URL: tc.serverURL, PublicKey: tc.key}, baseline: baseline, options: Options{Offline: true}}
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

func TestCatalogueRequiresOptInForAutomaticFallback(t *testing.T) {
	c := client{
		server:   &server{URL: "https://catalogue.invalid/", PublicKey: sourcePublicKey},
		baseline: baseline,
		transport: catalogueRoundTrip(func(req *http.Request) (*http.Response, error) {
			return nil, io.EOF
		}),
	}
	r, err := c.load(t.Context())
	if !errors.Is(err, ErrDownload) || !errors.Is(err, ErrUnavailable) || r.Source() == Fallback {
		t.Fatalf("got %q, %v, want an outage reported without automatic fallback", r.Source(), err)
	}
}

func TestCatalogueFallsBackIfTheConnectionClosesBeforeHeaders(t *testing.T) {
	for _, failure := range []error{io.EOF, io.ErrUnexpectedEOF, syscall.ECONNRESET} {
		c := testClient("https://catalogue.invalid/", catalogueRoundTrip(func(req *http.Request) (*http.Response, error) {
			return nil, failure
		}))
		if r, err := c.load(t.Context()); err != nil || r.Source() != Fallback {
			t.Errorf("%v: got %q, %v, want fallback", failure, r.Source(), err)
		}
	}
}

func TestCatalogueHeaderDeadlineDoesNotHideRejections(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
		want   string
	}{
		{"certificate", &tls.CertificateVerificationError{Err: errors.New("untrusted")}, 0, "TLS certificate"},
		{"access denied", nil, http.StatusForbidden, "HTTP 403"},
		{"redirect", nil, http.StatusFound, "HTTP 302"},
		{"invalid signature", nil, http.StatusOK, "catalogue signature"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := testClient("https://catalogue.invalid/", catalogueRoundTrip(func(req *http.Request) (*http.Response, error) {
					time.Sleep(phaseTimeout)
					if tc.err != nil {
						return nil, tc.err
					}
					return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(`{"catalogue":"e30="}`))}, nil
				}))
				if _, err := c.load(t.Context()); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("got %v, want %s even at the header deadline", err, tc.want)
				}
			})
		})
	}
}

func TestCatalogueRejectsPlainHTTPOnAnHTTPSConnection(t *testing.T) {
	// The endpoint answers, but cannot negotiate TLS.
	server := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(server.Close)
	c := testClient(strings.Replace(server.URL, "http://", "https://", 1), server.Client().Transport)
	_, err := c.load(t.Context())
	if !errors.Is(err, ErrConnection) || !strings.Contains(err.Error(), "catalogue server or proxy") {
		t.Fatalf("got %v, want a connection error naming both possible endpoints", err)
	}
}

func TestCatalogueDoesNotInferOutagesFromOperationNames(t *testing.T) {
	// Once a connection opened, the text and operation labels of subsequent
	// errors cannot turn a broken exchange into an unavailable server.
	c := testClient("https://catalogue.invalid/", catalogueRoundTrip(func(req *http.Request) (*http.Response, error) {
		return nil, &net.OpError{Op: "dial", Err: errors.New("invalid response")}
	}))
	if _, err := c.load(t.Context()); !errors.Is(err, ErrConnection) {
		t.Fatalf("got %v, want a connection error", err)
	}
}

func TestCatalogueFallsBackWhenDNSFails(t *testing.T) {
	resolver := &net.Resolver{
		PreferGo: true,
		Dial: func(context.Context, string, string) (net.Conn, error) {
			return nil, &net.DNSError{Err: "no such host", Name: "catalogue.invalid"}
		},
	}
	transport := newTransport(resolver)
	transport.Proxy = nil
	c := testClient("https://catalogue.invalid/", transport)
	revision, err := c.load(t.Context())
	if err != nil || revision.Source() != Fallback {
		t.Fatalf("got source %q, error %v, want the baseline", revision.Source(), err)
	}
	if cause := revision.FallbackCause(); !errors.Is(cause, ErrUnavailable) ||
		cause.Error() != "hostname lookup failed for the catalogue server or proxy" {
		t.Fatalf("got %v, want a hostname lookup warning without the address", cause)
	}
	c.options.AllowFallback = false
	_, err = c.load(t.Context())
	var dns *net.DNSError
	if !errors.Is(err, ErrUnavailable) || !errors.As(err, &dns) ||
		!strings.Contains(err.Error(), "hostname lookup failed") || strings.Contains(err.Error(), "catalogue.invalid") {
		t.Fatalf("got %v, want DNS failure with the cause preserved and hostname omitted", err)
	}
}

// stalledBody blocks until the idle timeout cancels the request.
type stalledBody struct{ ctx context.Context }

func (b stalledBody) Read([]byte) (int, error) {
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

// slowBody sends a byte of JSON whitespace every twelve seconds before
// delivering the signed document. The simulated clock avoids a real wait.
type slowBody struct {
	ctx     context.Context
	padding int
	reader  io.Reader
}

func (b *slowBody) Read(buf []byte) (int, error) {
	if b.reader == nil {
		select {
		case <-time.After(12 * time.Second):
			if b.padding > 0 {
				b.padding--
				return copy(buf, " "), nil
			}
			b.reader = bytes.NewReader(baseline)
		case <-b.ctx.Done():
			return 0, b.ctx.Err()
		}
	}
	return b.reader.Read(buf)
}

func TestCatalogueBoundsSlowDownloads(t *testing.T) {
	for _, tc := range []struct {
		name        string
		padding     int
		duration    time.Duration
		wantTimeout bool
	}{
		{"steady progress", 10, 132 * time.Second, false},
		{"overall deadline", 20, 3 * time.Minute, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := testClient("https://catalogue.invalid/", catalogueRoundTrip(func(req *http.Request) (*http.Response, error) {
					body := &slowBody{ctx: req.Context(), padding: tc.padding}
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(body)}, nil
				}))
				start := time.Now()
				r, err := c.load(t.Context())
				if elapsed := time.Since(start); elapsed != tc.duration {
					t.Fatalf("download took %v, want %v (error %v)", elapsed, tc.duration, err)
				}
				if tc.wantTimeout {
					if !errors.Is(err, ErrDownload) || errors.Is(err, ErrUnavailable) {
						t.Fatalf("got %v, want an incomplete download", err)
					}
				} else if err != nil || r.Source() != Remote {
					t.Fatalf("got source %q, error %v, want the verified download", r.Source(), err)
				}
			})
		})
	}
}

func TestCatalogueCanReadABodyWhenHeadersArriveAtTheDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := testClient("https://catalogue.invalid/", catalogueRoundTrip(func(req *http.Request) (*http.Response, error) {
			time.Sleep(phaseTimeout)
			synctest.Wait()
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(&slowBody{ctx: req.Context()})}, nil
		}))
		revision, err := c.load(t.Context())
		if err != nil || revision.Source() != Remote {
			t.Fatalf("got source %q, error %v, want the verified download", revision.Source(), err)
		}
	})
}

// silentPeer reads the request but sends no reply headers.
func silentPeer(t *testing.T, method string) func(context.Context, string, string) (net.Conn, error) {
	return func(context.Context, string, string) (net.Conn, error) {
		conn, peer := net.Pipe()
		go func() {
			defer peer.Close()
			req, err := http.ReadRequest(bufio.NewReader(peer))
			if err != nil || req.Method != method {
				t.Errorf("expected a %s request, got %v, %v", method, req, err)
				return
			}
			_, _ = io.Copy(io.Discard, peer)
		}()
		return conn, nil
	}
}

func TestCatalogueBoundsAStalledProxyTunnel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		transport := newTransport(nil)
		transport.Proxy = http.ProxyURL(&url.URL{Scheme: "http", Host: "proxy.invalid"})
		transport.DialContext = silentPeer(t, http.MethodConnect)
		c := testClient("https://catalogue.invalid/", transport)
		start := time.Now()
		r, err := c.load(t.Context())
		if elapsed := time.Since(start); elapsed != time.Minute || r.Source() != Fallback || err != nil {
			t.Fatalf("after %v got %q, %v, want fallback after one minute", elapsed, r.Source(), err)
		}
	})
}

func TestCatalogueFallsBackAfterWaitingForHeaders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		transport := newTransport(nil)
		transport.Proxy = nil
		transport.DialTLSContext = silentPeer(t, http.MethodGet)
		c := testClient("https://catalogue.invalid/", transport)
		start := time.Now()
		revision, err := c.load(t.Context())
		if elapsed := time.Since(start); elapsed != 5*time.Second {
			t.Fatalf("header deadline after %v, want five seconds", elapsed)
		}
		if err != nil || revision.Source() != Fallback {
			t.Fatalf("got source %q, error %v, want the baseline", revision.Source(), err)
		}
	})
}

func TestCatalogueFailsOnAStalledResponseBody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := testClient("https://catalogue.invalid/", catalogueRoundTrip(func(req *http.Request) (*http.Response, error) {
			body := io.MultiReader(strings.NewReader("{"), stalledBody{req.Context()})
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(body)}, nil
		}))
		start := time.Now()
		_, err := c.load(t.Context())
		if elapsed := time.Since(start); elapsed != time.Minute {
			t.Fatalf("idle timeout after %v, want one minute", elapsed)
		}
		if err == nil || !strings.Contains(err.Error(), "complete catalogue response") {
			t.Fatalf("got %v, want an incomplete response error", err)
		}
	})
}

func TestCatalogueLimitsTheDecompressedResponse(t *testing.T) {
	// Whitespace following a valid signed response is legal JSON. It still
	// counts toward the size limit even if gzip compresses it to a few KiB.
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(baseline); err != nil {
		t.Fatal(err)
	}
	padding := bytes.Repeat([]byte(" "), 1<<16)
	for n := 0; n < maxDownload; n += len(padding) {
		if _, err := w.Write(padding); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(buf.Bytes())
	}))
	t.Cleanup(srv.Close)
	c := testClient(srv.URL, srv.Client().Transport)
	if _, err := c.load(t.Context()); err == nil || !strings.Contains(err.Error(), "16 MiB") {
		t.Fatalf("got %v, want the size limit error", err)
	}
}

func TestCatalogueChecksHTTP2RepliesAndRejectsStreamResets(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Errorf("negotiated %s, want HTTP/2", r.Proto)
		}
		switch r.URL.Path {
		case "/valid":
			_, _ = w.Write(baseline)
		case "/unsigned":
			_, _ = io.WriteString(w, `{"catalogue":"e30="}`)
		case "/reset":
			// Abort just this stream before sending headers. The peer
			// responded at the protocol level, so a fallback would hide it.
			panic(http.ErrAbortHandler)
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)

	transport := newTransport(nil)
	transport.Proxy = nil
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	transport.TLSClientConfig = &tls.Config{RootCAs: roots}
	c := testClient(server.URL+"/valid", transport)
	if revision, err := c.load(t.Context()); err != nil || revision.Source() != Remote {
		t.Fatalf("got %q, %v, want a verified HTTP/2 download", revision.Source(), err)
	}
	for _, tc := range []struct{ path, want string }{
		{"/unsigned", "catalogue signature"},
		{"/reset", ErrConnection.Error()},
		{"/unavailable", "HTTP 503"},
	} {
		c := testClient(server.URL+tc.path, transport)
		if _, err := c.load(t.Context()); !errors.Is(err, ErrDownload) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want a download error containing %q", tc.path, err, tc.want)
		}
	}
}

func TestCatalogueRejectsRedirectsAndHTTPFailures(t *testing.T) {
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
			_, err := c.load(t.Context())
			if !errors.Is(err, ErrDownload) || !strings.Contains(err.Error(), fmt.Sprintf("HTTP %d", status)) {
				t.Fatalf("got %v, want HTTP %d error", err, status)
			}
		})
	}
}

func TestProxyCredentialsRequireHTTPS(t *testing.T) {
	for _, tc := range []struct {
		name, scheme string
		user         *url.Userinfo
		want         error
	}{
		{"HTTP with credentials", "http", url.UserPassword("user", "password"), errInsecureProxy},
		{"HTTP with empty username", "http", url.User(""), errInsecureProxy},
		{"SOCKS5 with username", "socks5", url.User("user"), errInsecureProxy},
		{"SOCKS5H with credentials", "socks5h", url.UserPassword("user", "password"), errInsecureProxy},
		{"anonymous HTTP", "http", nil, nil},
		{"HTTPS with credentials", "https", url.UserPassword("user", "password"), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proxy := &url.URL{Scheme: tc.scheme, Host: "proxy.invalid", User: tc.user}
			if err := checkProxyCredentials(proxy); !errors.Is(err, tc.want) {
				t.Errorf("checkProxyCredentials = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestCatalogueFallsBackOnlyWhenTheProxyCannotBeReached(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
	}{
		{"unreachable proxy", 0},
		{"bad gateway", http.StatusBadGateway},
		{"unavailable", http.StatusServiceUnavailable},
		{"gateway timeout", http.StatusGatewayTimeout},
		{"access denied", http.StatusForbidden},
		{"authentication required", http.StatusProxyAuthRequired},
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
				proxyURL.Scheme = "https"
				proxyURL.User = url.UserPassword("test-user", "test-password")
				proxy.Close()
			}
			// Force even the loopback destination through a local proxy.
			transport := newTransport(nil)
			transport.Proxy = http.ProxyURL(proxyURL)
			c := testClient("https://127.0.0.1/catalogue", transport)
			revision, err := c.load(t.Context())
			if tc.status != 0 {
				if !errors.Is(err, ErrDownload) || !strings.Contains(err.Error(), fmt.Sprintf("proxy returned HTTP %d", tc.status)) {
					t.Fatalf("got %v, want proxy HTTP %d error", err, tc.status)
				}
				return
			}
			if err != nil || revision.Source() != Fallback {
				t.Fatalf("got source %q, error %v, want the baseline", revision.Source(), err)
			}
			var op *net.OpError
			if cause := revision.FallbackCause(); !errors.As(cause, &op) ||
				cause.Error() != "could not connect to the catalogue server or proxy" {
				t.Fatalf("got %v, want the dial failure without proxy details", cause)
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
		{"duplicate component", `{"purpose":"prompt-jail/catalogue","schema":1,"version":1,"definitions":[` + entry + "," + entry + "]}", "more than once"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parse([]byte(tc.document)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error containing %q", err, tc.want)
			}
		})
	}
}

// baselineWithMetadata keeps the real keyed Cosign signature from the
// source build and adds synthetic log and timestamp data. These fields
// must neither invalidate the signature nor substitute for it.
func baselineWithMetadata(t *testing.T, alter func(envelope, bundle map[string]any)) []byte {
	t.Helper()
	var envelope map[string]any
	if err := json.Unmarshal(baseline, &envelope); err != nil {
		t.Fatal(err)
	}
	bundle := envelope["bundle"].(map[string]any)
	material := bundle["verificationMaterial"].(map[string]any)
	material["publicKey"] = map[string]string{"hint": "untrusted-hint"}
	material["tlogEntries"] = json.RawMessage(`[{"logIndex":"42","integratedTime":"1700000000"}]`)
	material["timestampVerificationData"] = json.RawMessage(`{"rfc3161Timestamps":[{"signedTimestamp":"AQID"}]}`)
	if alter != nil {
		alter(envelope, bundle)
	}
	body, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestCatalogueIgnoresOptionalBundleMetadata(t *testing.T) {
	c := client{baseline: baselineWithMetadata(t, nil)}
	if _, err := c.load(t.Context()); err != nil {
		t.Fatalf("valid signature with extra metadata: %v", err)
	}
}

func TestCatalogueRejectsTamperedEmbeddedBaseline(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alter func(envelope, bundle map[string]any)
	}{
		{"changed catalogue", func(envelope, _ map[string]any) {
			envelope["catalogue"] = []byte(`{"purpose":"prompt-jail/catalogue","schema":1,"version":100,"definitions":[]}`)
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
		{"missing signature", func(_, bundle map[string]any) {
			delete(bundle["messageSignature"].(map[string]any), "signature")
		}},
		{"different digest", func(_, bundle map[string]any) {
			message := bundle["messageSignature"].(map[string]any)
			message["messageDigest"].(map[string]any)["digest"] = make([]byte, sha256.Size)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := client{baseline: baselineWithMetadata(t, tc.alter)}
			if _, err := c.load(t.Context()); err == nil || !strings.Contains(err.Error(), "catalogue signature") {
				t.Fatalf("changed signature material: got %v, want signature error", err)
			}
		})
	}
}
