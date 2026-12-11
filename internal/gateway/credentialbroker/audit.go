package credentialbroker

import (
	"bufio"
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

// AuditRefusalLimit is the space reserved for refusals and their marker.
const AuditRefusalLimit = 4 << 20

// AuditCredentialUseLimit is the space reserved for credential use.
const AuditCredentialUseLimit = AuditFileLimit - AuditRefusalLimit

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

// AuditFile appends Git events to a gateway-owned file. Close it after
// stopping the broker.
type AuditFile struct {
	file *os.File

	mu                 sync.Mutex
	refusalBytes       int64
	credentialBytes    int64
	refusalsSuppressed bool
}

func (b *Broker) recordAuditOrRefuse(w http.ResponseWriter, event auditEvent) bool {
	if err := b.audit.record(event); err != nil {
		http.Error(w, auditUnavailable, http.StatusServiceUnavailable)
		return false
	}
	return true
}

// readUsage runs while the opener holds the file lock. It accounts for every
// complete line and removes an interrupted append at the end of the file.
func (a *AuditFile) readUsage() error {
	reader := bufio.NewReader(a.file)
	for {
		line, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			if len(line) != 0 {
				return a.file.Truncate(a.refusalBytes + a.credentialBytes)
			}
			return nil
		}
		if err != nil {
			return err
		}
		var event struct {
			Event string `json:"event"`
		}
		if err := json.Unmarshal(line, &event); err != nil || event.Event == "" {
			return errors.New("invalid credential broker audit event")
		}
		if event.Event == auditCredentialUse {
			a.credentialBytes += int64(len(line))
		} else {
			a.refusalBytes += int64(len(line))
		}
		if event.Event == auditSuppressed {
			a.refusalsSuppressed = true
		}
	}
}

func (a *AuditFile) record(event auditEvent) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	refusal := event.Event != auditCredentialUse
	if refusal && a.refusalsSuppressed {
		return nil
	}

	event.At = time.Now().UTC()
	line, err := auditLine(event)
	if err != nil {
		return err
	}

	if refusal {
		// Reserve bytes for the marker within the refusal allowance.
		const markerReserve = 128
		if a.refusalBytes+int64(len(line)) > AuditRefusalLimit-markerReserve {
			marker, err := auditLine(auditEvent{At: event.At, Event: auditSuppressed})
			if err != nil {
				return err
			}
			if err := a.appendLine(marker, &a.refusalBytes, AuditRefusalLimit); err != nil {
				return err
			}
			a.refusalsSuppressed = true
			return nil
		}
		return a.appendLine(line, &a.refusalBytes, AuditRefusalLimit)
	}
	return a.appendLine(line, &a.credentialBytes, AuditCredentialUseLimit)
}

func auditLine(event auditEvent) ([]byte, error) {
	data, err := json.Marshal(event)
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func (a *AuditFile) appendLine(line []byte, used *int64, limit int64) error {
	size := a.refusalBytes + a.credentialBytes
	length := int64(len(line))
	if length > limit-*used || length > AuditFileLimit-size {
		return errors.New("the credential broker audit allowance is full")
	}
	n, err := a.file.Write(line)
	if n == len(line) && err == nil {
		*used += length
		return nil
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
func (a *AuditFile) Close() error { return a.file.Close() }
