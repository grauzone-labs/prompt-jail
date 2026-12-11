package credentialbroker

import (
	"errors"
	"net/http"
	"os"
	"sync"
	"time"
)

// AuditFileLimit is the largest audit file the credential broker will write.
const AuditFileLimit = 16 << 20

const auditUnavailable = "the gateway could not write the credential broker audit event"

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

type auditFile struct {
	file *os.File
	mu   sync.Mutex
}

func (f *auditFile) Write(event []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	info, err := f.file.Stat()
	if err != nil {
		return 0, err
	}
	if int64(len(event)) > AuditFileLimit-info.Size() {
		return 0, errors.New("the credential broker audit file is full")
	}
	n, err := f.file.Write(event)
	if err != nil && n > 0 {
		// Keep an interrupted append from leaving an incomplete JSON line.
		return 0, errors.Join(err, f.file.Truncate(info.Size()))
	}
	return n, err
}

func (f *auditFile) Close() error { return f.file.Close() }
