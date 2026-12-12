package credentialbroker

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var discardHTTPLog = log.New(io.Discard, "", 0)

// ProviderResult is a fixed status label safe to show on the management channel.
type ProviderResult string

const (
	resultAccessRejected        ProviderResult = "access-rejected"
	resultCertificateRejected   ProviderResult = "certificate-rejected"
	resultUnreachable           ProviderResult = "unreachable"
	resultRepositoryUnavailable ProviderResult = "repository-unavailable"
	resultRequestRefused        ProviderResult = "request-refused"
	resultUnexpectedResponse    ProviderResult = "unexpected-response"
	resultGitResponse           ProviderResult = "git-response"
	resultInterrupted           ProviderResult = "stream-interrupted"
)

const gitRequestTimeout = 30 * time.Minute
const auditUnavailable = "the gateway could not write the credential broker audit event. Ask the gateway operator to run broker status."

// Pace admission before taking a token or the audit lock. Each queue is
// bounded by the listener limits. Management commands use neither queue.
const (
	connectedInterval = time.Second / 4
	refusalInterval   = time.Second / 20
)

func (b *Broker) waitForGitRequest(ctx context.Context, connected bool) bool {
	ticker := b.refusedRequests
	if connected {
		ticker = b.connectedRequests
	}
	select {
	case <-ctx.Done():
		return false
	case <-ticker.C:
		return ctx.Err() == nil
	}
}

func (b *Broker) recordAuditOrRefuse(w http.ResponseWriter, event auditEvent) bool {
	if err := b.audit.record(event); err != nil {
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
	provider, connected := b.providers.forDestination(dest.scope)
	if !b.waitForGitRequest(r.Context(), valid && connected) {
		return
	}
	if !valid {
		if b.recordAuditOrRefuse(w, auditEvent{Event: auditInvalidRequest, Host: dest.host}) {
			http.Error(w, "the credential broker expects a Git smart HTTP request. Use /git/<host>/<repository-path> without the provider scheme.", http.StatusBadRequest)
		}
		return
	}
	address := dest.address()
	event := auditEvent{
		Destination: address.String(), Operation: dest.operation,
	}
	if !connected {
		event.Event = auditDestinationRefusal
		if b.recordAuditOrRefuse(w, event) {
			http.Error(w, "the Git host or organisation is not connected. Check the remote URL or ask the gateway operator to connect the provider.", http.StatusForbidden)
		}
		return
	}

	event.Provider = provider
	b.mu.RLock()
	credential := b.tokens[provider]
	var authorization string
	if credential != nil {
		// net/http needs an immutable header independent of later withdrawal.
		authorization = string(credential.authorization)
	}
	b.mu.RUnlock()
	if credential == nil {
		event.Event = auditMissingToken
		if b.recordAuditOrRefuse(w, event) {
			http.Error(w, "the gateway holds no token for this Git provider. Ask the gateway operator to hand over a token with broker put.", http.StatusServiceUnavailable)
		}
		return
	}

	event.Event = auditCredentialUse
	event.RequestID = rand.Text()
	if !b.recordAuditOrRefuse(w, event) {
		return
	}
	result := b.forwardGit(w, r, address, dest, authorization)
	b.mu.Lock()
	if b.tokens[provider] == credential {
		credential.lastResult = result
	}
	// The response is already determined. Never wait for disk space or
	// a slow writer to record the outcome. Close disables sends under mu.
	select {
	case b.results <- auditEvent{Event: auditCredentialResult, At: time.Now().UTC(), RequestID: event.RequestID, Result: result}:
	default:
	}
	b.mu.Unlock()
	if result == resultInterrupted {
		// Mark a partial stream as incomplete even on a chunked response.
		panic(http.ErrAbortHandler)
	}
}

func (b *Broker) forwardGit(w http.ResponseWriter, r *http.Request, address url.URL, dest destination, authorization string) ProviderResult {
	ctx, cancel := context.WithTimeout(r.Context(), gitRequestTimeout)
	defer cancel()
	address.Path += "/" + dest.operation
	address.RawQuery = dest.query
	req := (&http.Request{
		Method: r.Method, URL: &address, Header: make(http.Header),
		Body: r.Body, ContentLength: r.ContentLength,
	}).WithContext(ctx)
	req.Header.Set("Authorization", authorization)
	req.Header.Set("Accept", dest.responseMediaType)
	if userAgent := r.UserAgent(); gitUserAgent(userAgent) {
		req.Header.Set("User-Agent", userAgent)
	} else {
		req.Header.Set("User-Agent", "git/prompt-jail")
	}
	if r.Method == http.MethodPost {
		req.Header.Set("Content-Type", dest.requestMediaType)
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
		var certificateError *tls.CertificateVerificationError
		if errors.As(err, &certificateError) {
			http.Error(w, "the gateway could not verify the Git provider certificate", http.StatusBadGateway)
			return resultCertificateRejected
		}
		http.Error(w, "the gateway could not reach the Git provider", http.StatusBadGateway)
		return resultUnreachable
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusNotFound {
			http.Error(w, "the Git provider could not find this repository or the token cannot access it", http.StatusNotFound)
			return resultRepositoryUnavailable
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			http.Error(w, "the Git provider denied access. Ask the gateway operator to check the token and run broker status.", http.StatusBadGateway)
			return resultAccessRejected
		}
		http.Error(w, "the Git provider refused this request", http.StatusBadGateway)
		return resultRequestRefused
	}
	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || mediaType != dest.responseMediaType {
		http.Error(w, "the Git provider did not return a Git response", http.StatusBadGateway)
		return resultUnexpectedResponse
	}
	w.Header().Set("Content-Type", mediaType)
	if _, err := io.Copy(w, resp.Body); err != nil {
		return resultInterrupted
	}
	return resultGitResponse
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
