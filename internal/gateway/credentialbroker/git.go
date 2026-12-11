package credentialbroker

import (
	"context"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var discardHTTPLog = log.New(io.Discard, "", 0)

const auditUnavailable = "the gateway could not write the credential broker audit event"

const gitRequestTimeout = 30 * time.Minute

type auditEvent struct {
	At          time.Time `json:"at"`
	Event       string    `json:"event"`
	Provider    string    `json:"provider,omitempty"`
	Host        string    `json:"host,omitempty"`
	Destination string    `json:"destination,omitempty"`
	Operation   string    `json:"operation,omitempty"`
}

func (b *Broker) record(w http.ResponseWriter, event auditEvent) bool {
	b.auditMu.Lock()
	defer b.auditMu.Unlock()
	event.At = time.Now().UTC()
	if err := b.audit.Encode(event); err != nil {
		http.Error(w, auditUnavailable, http.StatusServiceUnavailable)
		return false
	}
	return true
}

func (b *Broker) serveGit(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodPost {
		// Git responses can arrive while a request body is still streaming.
		_ = http.NewResponseController(w).EnableFullDuplex()
	}
	dest, valid := parseDestination(r)
	if !valid {
		if b.record(w, auditEvent{Event: "git-refused-invalid", Host: dest.host}) {
			http.Error(w, "the credential broker expects a Git smart HTTP request", http.StatusBadRequest)
		}
		return
	}
	address := dest.address()
	event := auditEvent{Destination: address.String(), Operation: dest.operation}
	provider, ok := b.providers.byScope[dest.scope]
	if !ok {
		event.Event = "git-refused-destination"
		if b.record(w, event) {
			http.Error(w, "the Git host or organisation is not connected", http.StatusForbidden)
		}
		return
	}

	event.Provider = provider.ID
	b.mu.RLock()
	token := b.tokens[provider.ID]
	b.mu.RUnlock()
	if token == "" {
		event.Event = "git-refused-missing-token"
		if b.record(w, event) {
			http.Error(w, "the gateway holds no token for this Git provider", http.StatusServiceUnavailable)
		}
		return
	}

	event.Event = "git-credential-use"
	if !b.record(w, event) {
		return
	}
	b.forwardGit(w, r, address, dest, token)
}

func (b *Broker) forwardGit(w http.ResponseWriter, r *http.Request, address url.URL, dest destination, token string) {
	ctx, cancel := context.WithTimeout(r.Context(), gitRequestTimeout)
	defer cancel()
	address.Path += "/" + dest.operation
	address.RawQuery = dest.query
	req := (&http.Request{
		Method: r.Method, URL: &address, Header: make(http.Header),
		Body: r.Body, ContentLength: r.ContentLength,
	}).WithContext(ctx)
	// A nonempty user name works with GitHub and with Azure DevOps PATs.
	req.SetBasicAuth("git", token)
	req.Header.Set("Accept", dest.mediaType)
	if userAgent := r.UserAgent(); gitUserAgent(userAgent) {
		req.Header.Set("User-Agent", userAgent)
	} else {
		req.Header.Set("User-Agent", "git/prompt-jail")
	}
	if r.Method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-"+dest.operation+"-request")
		if r.Header.Get("Content-Encoding") == "gzip" {
			req.Header.Set("Content-Encoding", "gzip")
		}
	}
	switch protocol := r.Header.Get("Git-Protocol"); protocol {
	case "version=1", "version=2":
		req.Header.Set("Git-Protocol", protocol)
	}

	// RoundTrip performs a single request. Redirects and login responses
	// are kept on the provider side of the broker.
	resp, err := b.transport.RoundTrip(req)
	if err != nil {
		http.Error(w, "the gateway could not reach the Git provider", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusNotFound {
			http.Error(w, "the Git provider could not find this repository", http.StatusNotFound)
			return
		}
		http.Error(w, "the Git provider refused this request", http.StatusBadGateway)
		return
	}
	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || mediaType != dest.mediaType {
		http.Error(w, "the Git provider did not return a Git response", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", mediaType)
	if _, err := io.Copy(w, resp.Body); err != nil {
		// Mark a partial stream as incomplete even on a chunked response.
		panic(http.ErrAbortHandler)
	}
}

func gitUserAgent(value string) bool {
	version, ok := strings.CutPrefix(value, "git/")
	if !ok || len(version) == 0 || len(version) > 40 || version[0] < '0' || version[0] > '9' {
		return false
	}
	for _, c := range version {
		if !asciiLetterOrDigit(c) && c != '.' && c != '-' {
			return false
		}
	}
	return true
}
