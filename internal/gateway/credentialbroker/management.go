package credentialbroker

import (
	"encoding/base64"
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
var errInvalidSocketPath = errors.New("use an absolute, clean path for the credential broker management socket")

// ProviderStatus reports token presence and the latest provider result for the
// current token. Tokens and upstream response text are never returned.
type ProviderStatus struct {
	ID         string         `json:"id"`
	HasToken   bool           `json:"hasToken"`
	LastResult ProviderResult `json:"lastResult,omitempty"`
}

type brokerCredential struct {
	authorization []byte         // Protected by Broker.mu.
	lastResult    ProviderResult // Protected by Broker.mu.
}

// BrokerStatus reports token presence and audit file usage.
type BrokerStatus struct {
	Providers []ProviderStatus `json:"providers"`
	Audit     AuditStatus      `json:"audit"`
}

// AuditRotation reports the previous audit file's path and whether the
// gateway confirmed that the directory change was durable.
type AuditRotation struct {
	Archive string `json:"archive"`
	Durable bool   `json:"durable"`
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
		if credential := b.tokens[id]; credential != nil {
			clear(credential.authorization)
		}
		delete(b.tokens, id)
		b.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	default:
		w.Header().Set("Allow", "PUT, DELETE")
		http.Error(w, "use PUT or DELETE for a connected Git provider", http.StatusMethodNotAllowed)
	}
}

// The socket protocol only exposes these fixed rotation errors.
var rotationErrors = map[int]error{
	http.StatusConflict:           errAuditArchiveExists,
	http.StatusForbidden:          errAuditDirectoryReadOnly,
	http.StatusPreconditionFailed: errAuditMoved,
	http.StatusServiceUnavailable: errors.New("cannot rotate the credential broker audit file"),
}

func (b *Broker) rotateAudit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "use POST to rotate the audit file", http.StatusMethodNotAllowed)
		return
	}
	archive, err := b.audit.rotate()
	if archive != "" {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(AuditRotation{Archive: archive, Durable: err == nil})
		return
	}
	for status, cause := range rotationErrors {
		if errors.Is(err, cause) {
			http.Error(w, cause.Error(), status)
			return
		}
	}
	http.Error(w, rotationErrors[http.StatusServiceUnavailable].Error(), http.StatusServiceUnavailable)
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
	// Read one extra byte to detect overflow without ever growing a buffer.
	const prefix = "git:"
	var plain [len(prefix) + MaxTokenBytes + 1]byte
	defer clear(plain[:])
	copy(plain[:], prefix)
	token, err := ReadTokenInput(r.Body, plain[len(prefix):])
	if err != nil || !validToken(token) {
		http.Error(w, errInvalidToken.Error(), http.StatusBadRequest)
		return
	}
	b.mu.Lock()
	if r.Context().Err() != nil {
		b.mu.Unlock()
		return
	}
	if credential := b.tokens[id]; credential != nil {
		clear(credential.authorization)
	}
	// Both GitHub and Azure DevOps accept a nonempty Basic user name.
	auth := base64.StdEncoding.AppendEncode([]byte("Basic "), plain[:len(prefix)+len(token)])
	b.tokens[id] = &brokerCredential{authorization: auth}
	b.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

// ReadTokenInput reads into the caller's fixed buffer until a clean EOF.
// Leave one extra byte for overflow detection and clear the buffer after use.
func ReadTokenInput(r io.Reader, buf []byte) ([]byte, error) {
	for used := 0; used < len(buf); {
		n, err := r.Read(buf[used:])
		used += n
		if err == io.EOF && used < len(buf) {
			return buf[:used], nil
		}
		if err != nil || n == 0 {
			break
		}
	}
	return nil, errInvalidToken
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
