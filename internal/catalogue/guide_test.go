package catalogue

import (
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"testing/iotest"
)

// Exercise the messages quoted in the error reference without tying the
// wording of the recovery advice to the implementation.
func TestCatalogueErrorGuide(t *testing.T) {
	guide, err := os.ReadFile("../../docs/catalogue-errors.md")
	if err != nil {
		t.Fatal(err)
	}
	var messages strings.Builder
	record := func(err error) {
		t.Helper()
		if err == nil {
			t.Fatal("expected an error for the guide example")
		}
		messages.WriteString(err.Error())
		messages.WriteByte('\n')
	}
	for _, err := range []error{
		ErrConnection, ErrCertificate, ErrUnavailable,
		&dialError{cause: &net.DNSError{}}, &dialError{cause: io.EOF},
		proxyStatusError(403), proxyStatusError(407),
		checkFiles([]string{"requirements.txt"}, nil),
		checkFiles(nil, map[string][]byte{"extra": {}}),
		checkFiles(nil, map[string][]byte{"a:b": {}}),
		checkRevisionOrder(Revision{version: 1}, Revision{version: 2}),
		checkRevisionOrder(Revision{version: 2, documentDigest: [32]byte{1}}, Revision{version: 2}),
		documentError(io.EOF),
	} {
		record(err)
	}
	for _, status := range []int{200, 301, 302, 303, 307, 308, 401, 403, 404, 500, 502, 503, 504} {
		// A 200 response with a broken body exercises the read error.
		c := testClient("https://catalogue.invalid/", catalogueRoundTrip(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: status, Body: io.NopCloser(iotest.ErrReader(io.ErrUnexpectedEOF))}, nil
		}))
		_, err := c.load(t.Context())
		record(err)
	}

	const header = `{"purpose":"prompt-jail/catalogue",`
	const module = `{"yaml":"schema: 1\nkind: module\nname: example\nversion: '1'\ndescription: Example\n"}`
	for _, doc := range []string{
		`{`, `{"extra":1}`, `{"schema":false}`, `{"schema":1,"schema":1}`, `{}`,
		header + `"schema":0}`, header + `"schema":2}`, header + `"schema":1}`,
		header + `"schema":1,"version":1,"definitions":[{}]}`,
		header + `"schema":1,"version":1,"definitions":[` + module + `,` + module + `]}`,
	} {
		_, err := parse([]byte(doc))
		record(err)
	}
	tampered := baselineWithMetadata(t, func(envelope, _ map[string]any) {
		envelope["catalogue"] = []byte("changed")
	})
	for _, body := range [][]byte{nil, []byte(`{"catalogue":"e30="}`), tampered, make([]byte, maxDownload+1)} {
		_, err := (client{baseline: body}).load(t.Context())
		record(err)
	}

	// Check the diagnostic column and the quoted messages in list items.
	// Commands in the surrounding prose and recovery advice aren't errors.
	checked := 0
	for line := range strings.Lines(string(guide)) {
		switch {
		case strings.HasPrefix(line, "|"):
			line, _, _ = strings.Cut(line[1:], "|")
		case strings.HasPrefix(line, "- `"):
			// Only the first quotation in a warning is the diagnostic.
			line, _, _ = strings.Cut(line, " — ")
		case strings.HasPrefix(line, "- **"), strings.HasPrefix(line, "  "):
			// A rejection example or its continuation.
		default:
			continue
		}
		for i, excerpt := range strings.Split(line, "`") {
			if i%2 == 0 {
				continue
			}
			checked++
			if !strings.Contains(messages.String(), excerpt) {
				t.Errorf("no catalogue diagnostic contains guide excerpt %q", excerpt)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no diagnostic excerpts found in the error guide")
	}
}

func TestCatalogueBuildErrorGuide(t *testing.T) {
	guide, err := os.ReadFile("../../docs/catalogue-build.md")
	if err != nil {
		t.Fatal(err)
	}
	// Exercise Load's build settings decoder without rebuilding the CLI.
	original := serverSettings
	t.Cleanup(func() { serverSettings = original })
	for _, settings := range []string{
		`{`,
		`{"url":"http://catalogue.invalid"}`,
		`{"url":"https://catalogue.invalid","public_key":"!"}`,
		`{"url":"https://catalogue.invalid","public_key":"AA=="}`,
	} {
		serverSettings = []byte(settings)
		_, err := Load(t.Context(), Options{Offline: true})
		if err == nil {
			t.Fatalf("accepted invalid settings %s", settings)
		}
		if !strings.Contains(string(guide), "`"+err.Error()+"`") {
			t.Errorf("missing build error in guide: %v", err)
		}
	}
	_, err = (client{}).load(t.Context())
	if err == nil {
		t.Fatal("accepted a missing baseline")
	}
	// The reason following the baseline error varies with the bad input.
	prefix, _, _ := strings.Cut(err.Error(), ":")
	if !strings.Contains(string(guide), "`"+prefix+"`") {
		t.Errorf("missing baseline error in guide: %s", prefix)
	}
}
