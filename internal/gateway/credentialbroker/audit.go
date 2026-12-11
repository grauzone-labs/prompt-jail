package credentialbroker

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"sync"
	"time"
)

// AuditFileLimit is the largest audit file the credential broker will write.
const AuditFileLimit = 16 << 20

// AuditRefusalLimit is the ceiling for appending refusal events.
const AuditRefusalLimit = 4 << 20

const (
	auditUnavailable   = "the gateway could not write the credential broker audit event"
	auditCredentialUse = "git-credential-use"
	auditSuppressed    = "git-refusals-suppressed"
)

type auditEvent struct {
	At          time.Time `json:"at"`
	Event       string    `json:"event"`
	Provider    string    `json:"provider,omitempty"`
	Host        string    `json:"host,omitempty"`
	Destination string    `json:"destination,omitempty"`
	Operation   string    `json:"operation,omitempty"`
}

// AuditLog appends Git events to a gateway-owned file. Close it after
// stopping the broker.
type AuditLog struct {
	file *os.File

	mu                 sync.Mutex
	refusalsSuppressed bool
}

func (b *Broker) record(w http.ResponseWriter, event auditEvent) bool {
	if err := b.audit.record(event); err != nil {
		http.Error(w, auditUnavailable, http.StatusServiceUnavailable)
		return false
	}
	return true
}

func (a *AuditLog) record(event auditEvent) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	refusal := event.Event != auditCredentialUse
	if refusal && a.refusalsSuppressed {
		return nil
	}

	info, err := a.file.Stat()
	if err != nil {
		return err
	}
	size := info.Size()
	event.At = time.Now().UTC()
	line, err := auditLine(event)
	if err != nil {
		return err
	}

	if refusal {
		// Leave room for a marker before the refusal ceiling. Refusals
		// then continue without consuming the space for credential use.
		const markerReserve = 128
		if size+int64(len(line)) > AuditRefusalLimit-markerReserve {
			marker, err := auditLine(auditEvent{At: event.At, Event: auditSuppressed})
			if err != nil {
				return err
			}
			if size+int64(len(marker)) <= AuditRefusalLimit {
				if err := a.appendLine(marker, size); err != nil {
					return err
				}
			}
			a.refusalsSuppressed = true
			return nil
		}
	}
	return a.appendLine(line, size)
}

func auditLine(event auditEvent) ([]byte, error) {
	data, err := json.Marshal(event)
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func (a *AuditLog) appendLine(line []byte, size int64) error {
	if int64(len(line)) > AuditFileLimit-size {
		return errors.New("the credential broker audit file is full")
	}
	n, err := a.file.Write(line)
	if n == len(line) {
		return err
	}
	if err == nil {
		err = io.ErrShortWrite
	}
	if n > 0 {
		// Keep an interrupted append from leaving an incomplete JSON line.
		return errors.Join(err, a.file.Truncate(size))
	}
	return err
}

// Close releases the audit file and its lock.
func (a *AuditLog) Close() error { return a.file.Close() }
