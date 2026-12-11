package credentialbroker

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// MaxTokenBytes limits the PAT body of one handover or rotation request.
const MaxTokenBytes = 4096

const providersPath = "/providers"
const auditRotationPath = "/audit/rotate"

var errInvalidToken = errors.New("the token must be nonempty visible ASCII within the size limit")

// ProviderStatus reports token presence and the latest provider result for the
// current token. Tokens and upstream response text are never returned.
type ProviderStatus struct {
	ID         string `json:"id"`
	HasToken   bool   `json:"hasToken"`
	LastResult string `json:"lastResult,omitempty"`
}

type brokerCredential struct {
	token      string
	lastResult string // Protected by Broker.mu.
}

// BrokerStatus reports token presence and audit file usage.
type BrokerStatus struct {
	Providers []ProviderStatus `json:"providers"`
	Audit     AuditStatus      `json:"audit"`
}

type auditRotation struct {
	Archive string `json:"archive"`
}

func (b *Broker) serveManagement(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.IsAbs() || r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.NotFound(w, r)
		return
	}
	path := r.URL.EscapedPath()
	if path == auditRotationPath {
		b.rotateAudit(w, r)
		return
	}
	if path == providersPath && r.Method == http.MethodGet {
		b.writeStatus(w)
		return
	}
	id, ok := strings.CutPrefix(path, providersPath+"/")
	if !ok || !b.providers.knows(id) {
		http.NotFound(w, r)
		return
	}
	switch r.Method {
	case http.MethodPut:
		b.putToken(w, r, id)
	case http.MethodDelete:
		b.mu.Lock()
		delete(b.tokens, id)
		b.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	default:
		w.Header().Set("Allow", "PUT, DELETE")
		http.Error(w, "use PUT or DELETE for a connected Git provider", http.StatusMethodNotAllowed)
	}
}

func (b *Broker) rotateAudit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "use POST to rotate the audit file", http.StatusMethodNotAllowed)
		return
	}
	archive, err := b.audit.rotate()
	if errors.Is(err, errAuditArchiveExists) {
		http.Error(w, errAuditArchiveExists.Error(), http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, "cannot rotate the credential broker audit file", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(auditRotation{Archive: archive})
}

func (b *Broker) writeStatus(w http.ResponseWriter) {
	b.mu.RLock()
	status := make([]ProviderStatus, 0, len(b.providers.ids))
	for _, id := range b.providers.ids {
		info := ProviderStatus{ID: id}
		if credential := b.tokens[id]; credential != nil {
			info.HasToken = true
			info.LastResult = credential.lastResult
		}
		status = append(status, info)
	}
	b.mu.RUnlock()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(BrokerStatus{Providers: status, Audit: b.audit.status()})
}

func (b *Broker) putToken(w http.ResponseWriter, r *http.Request, id string) {
	token, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxTokenBytes))
	defer clear(token)
	if err != nil || !validToken(token) {
		http.Error(w, errInvalidToken.Error(), http.StatusBadRequest)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if r.Context().Err() != nil {
		return
	}
	b.tokens[id] = &brokerCredential{token: string(token)}
	w.WriteHeader(http.StatusNoContent)
}

func validToken(token []byte) bool {
	if len(token) == 0 || len(token) > MaxTokenBytes {
		return false
	}
	for _, c := range token {
		if c < '!' || c > '~' {
			return false
		}
	}
	return true
}
