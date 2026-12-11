package credentialbroker

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
)

// MaxTokenBytes limits the PAT body of one handover or rotation request.
const MaxTokenBytes = 4096

// ProviderStatus reports presence only. Tokens are never returned.
type ProviderStatus struct {
	ID       string `json:"id"`
	HasToken bool   `json:"hasToken"`
}

func (b *Broker) serveManagement(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.IsAbs() || r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.NotFound(w, r)
		return
	}
	path := r.URL.EscapedPath()
	if path == "/providers" && r.Method == http.MethodGet {
		b.writeStatus(w)
		return
	}
	id, ok := strings.CutPrefix(path, "/providers/")
	if _, known := b.providers.byID[id]; !ok || !known {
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

func (b *Broker) writeStatus(w http.ResponseWriter) {
	b.mu.RLock()
	status := make([]ProviderStatus, 0, len(b.providers.byID))
	for id := range b.providers.byID {
		status = append(status, ProviderStatus{ID: id, HasToken: b.tokens[id] != ""})
	}
	b.mu.RUnlock()
	slices.SortFunc(status, func(a, b ProviderStatus) int { return strings.Compare(a.ID, b.ID) })
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(status)
}

func (b *Broker) putToken(w http.ResponseWriter, r *http.Request, id string) {
	token, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxTokenBytes))
	defer clear(token)
	if err != nil || len(token) == 0 || !printableToken(token) {
		http.Error(w, "the token must be nonempty visible ASCII within the size limit", http.StatusBadRequest)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if r.Context().Err() != nil {
		return
	}
	b.tokens[id] = string(token)
	w.WriteHeader(http.StatusNoContent)
}

func printableToken(token []byte) bool {
	for _, c := range token {
		if c < '!' || c > '~' {
			return false
		}
	}
	return true
}
