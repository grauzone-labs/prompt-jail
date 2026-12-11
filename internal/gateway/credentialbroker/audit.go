package credentialbroker

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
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
	auditSummary       = "git-refusals-summary"

	// Reserve room for a marker and a shutdown summary, including samples
	// of up to three DNS host names.
	refusalSummaryReserve = 2 << 10
)

type auditEvent struct {
	At          time.Time `json:"at"`
	Event       string    `json:"event"`
	Provider    string    `json:"provider,omitempty"`
	Host        string    `json:"host,omitempty"`
	Destination string    `json:"destination,omitempty"`
	Operation   string    `json:"operation,omitempty"`

	destinationHost string
}

func (e auditEvent) knownHost() string {
	if e.Host != "" {
		return e.Host
	}
	return e.destinationHost
}

type refusalSummary struct {
	Count uint64    `json:"count"`
	First time.Time `json:"first"`
	Last  time.Time `json:"last"`
	Hosts []string  `json:"hosts,omitempty"`
}

func (s *refusalSummary) add(event auditEvent) {
	if s.Count == 0 {
		s.First = event.At
	}
	s.Count++
	s.Last = event.At
	if host := event.knownHost(); host != "" && len(s.Hosts) < 3 && !slices.Contains(s.Hosts, host) {
		s.Hosts = append(s.Hosts, host)
	}
}

// AuditFile appends Git events to a gateway-owned file. Close it after
// stopping the broker.
//
// Runtime collection (#14) needs to reclaim acknowledged records while the
// gateway runs. The management socket can carry complete events and their
// acknowledged offset. Serialize rotation with the writer to preserve
// unacknowledged records, reset the allowances and resume individual
// refusal logging without restarting the broker that holds the tokens.
type AuditFile struct {
	file *os.File

	mu                 sync.Mutex
	refusalBytes       int64
	credentialBytes    int64
	refusalsSuppressed bool
	summary            refusalSummary
}

// AuditStatus reports both allowances in bytes and whether individual
// refusal events are being suppressed.
type AuditStatus struct {
	RefusalBytes       int64 `json:"refusalBytes"`
	RefusalLimit       int64 `json:"refusalLimit"`
	CredentialUseBytes int64 `json:"credentialUseBytes"`
	CredentialUseLimit int64 `json:"credentialUseLimit"`
	RefusalsSuppressed bool  `json:"refusalsSuppressed"`
}

func (a *AuditFile) status() AuditStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	return AuditStatus{
		RefusalBytes:       a.refusalBytes,
		RefusalLimit:       AuditRefusalLimit,
		CredentialUseBytes: a.credentialBytes,
		CredentialUseLimit: AuditCredentialUseLimit,
		RefusalsSuppressed: a.refusalsSuppressed,
	}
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
	if a.file == nil {
		return os.ErrClosed
	}
	refusal := event.Event != auditCredentialUse
	event.At = time.Now().UTC()
	if refusal && a.refusalsSuppressed {
		a.summary.add(event)
		return nil
	}

	line, err := auditLine(event)
	if err != nil {
		return err
	}

	if refusal {
		if a.refusalBytes+int64(len(line)) > AuditRefusalLimit-refusalSummaryReserve {
			marker, err := auditLine(auditEvent{At: event.At, Event: auditSuppressed, Host: event.knownHost()})
			if err != nil {
				return err
			}
			if err := a.appendLine(marker, &a.refusalBytes, AuditRefusalLimit); err != nil {
				return err
			}
			a.refusalsSuppressed = true
			a.summary.add(event)
			return nil
		}
		return a.appendLine(line, &a.refusalBytes, AuditRefusalLimit)
	}
	return a.appendLine(line, &a.credentialBytes, AuditCredentialUseLimit)
}

func auditLine(event any) ([]byte, error) {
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

func (a *AuditFile) writeSuppressionSummary() error {
	if a.summary.Count == 0 {
		return nil
	}
	line, err := auditLine(struct {
		At    time.Time `json:"at"`
		Event string    `json:"event"`
		refusalSummary
	}{At: a.summary.Last, Event: auditSummary, refusalSummary: a.summary})
	if err != nil {
		return err
	}
	if int64(len(line)) > AuditRefusalLimit-a.refusalBytes {
		// The existing marker still records suppression after the space
		// reserved for shutdown summaries has been spent.
		return nil
	}
	return a.appendLine(line, &a.refusalBytes, AuditRefusalLimit)
}

// Close writes any pending summary that fits and releases the file lock.
func (a *AuditFile) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.file == nil {
		return nil
	}
	err := errors.Join(a.writeSuppressionSummary(), a.file.Close())
	a.file = nil
	return err
}
