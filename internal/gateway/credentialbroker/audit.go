package credentialbroker

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"sync"
	"time"
)

// AuditFileLimit is the largest audit file the credential broker will write.
const AuditFileLimit = 16 << 20

// AuditRefusalLimit is the space reserved for refusals and their marker.
const AuditRefusalLimit = 4 << 20

const (
	// AuditDestinationRefusalLimit is reserved for valid Git requests outside the configured scope.
	AuditDestinationRefusalLimit = 3 << 20
	// AuditOtherRefusalLimit covers malformed requests and requests without a token.
	AuditOtherRefusalLimit = AuditRefusalLimit - AuditDestinationRefusalLimit
	// AuditCredentialUseLimit is the space reserved for credential use.
	AuditCredentialUseLimit = AuditFileLimit - AuditRefusalLimit
)

const (
	auditVersion            = 1
	auditCredentialUse      = "git-credential-use"
	auditDestinationRefusal = "git-refused-destination"
	auditSuppressed         = "git-refusals-suppressed"
	auditSummary            = "git-refusals-summary"

	destinationRefusals = "destination-refusals"
	otherRefusals       = "other-refusals"

	// Reserve room for a marker and a summary of up to three scopes.
	refusalSummaryReserve = 2 << 10
)

type auditEvent struct {
	Version      int       `json:"version"`
	At           time.Time `json:"at"`
	Event        string    `json:"event"`
	Allowance    string    `json:"allowance,omitempty"`
	Provider     string    `json:"provider,omitempty"`
	Host         string    `json:"host,omitempty"`
	Organisation string    `json:"organisation,omitempty"`
	Destination  string    `json:"destination,omitempty"`
	Operation    string    `json:"operation,omitempty"`

	sampleScope refusalScope
}

type refusalScope struct {
	Host         string `json:"host"`
	Organisation string `json:"organisation,omitempty"`
}

func (e auditEvent) refusedScope() refusalScope {
	if e.Host != "" {
		return refusalScope{Host: e.Host, Organisation: e.Organisation}
	}
	return e.sampleScope
}

type refusalSummary struct {
	Count  uint64         `json:"count"`
	First  time.Time      `json:"first"`
	Last   time.Time      `json:"last"`
	Scopes []refusalScope `json:"scopes,omitempty"`
}

func (s *refusalSummary) add(event auditEvent) {
	if s.Count == 0 {
		s.First = event.At
	}
	s.Count++
	s.Last = event.At
	scope := event.refusedScope()
	if scope.Host == "" {
		return
	}
	if i := slices.Index(s.Scopes, scope); i >= 0 {
		s.Scopes = slices.Delete(s.Scopes, i, i+1)
	} else if len(s.Scopes) == 3 {
		s.Scopes = slices.Delete(s.Scopes, 0, 1)
	}
	s.Scopes = append(s.Scopes, scope)
}

// AuditFile appends Git events to a gateway-owned file. Close it after
// stopping the broker.
//
// Manual rotation preserves the previous file and resets the allowances
// while the gateway runs. Runtime collection and acknowledgement belong to #14.
type AuditFile struct {
	file *os.File
	path string

	mu          sync.Mutex
	credential  auditAllowance
	destination auditAllowance
	other       auditAllowance
}

type auditAllowance struct {
	name       string
	limit      int64
	used       int64
	suppressed bool
	summary    refusalSummary
}

func (a *AuditFile) allowance(event, allowance string) *auditAllowance {
	switch {
	case event == auditCredentialUse:
		return &a.credential
	case event == auditDestinationRefusal || allowance == destinationRefusals:
		return &a.destination
	default:
		// Treat markers from before the split as other refusals, so they
		// do not silently suppress the scoped destination records.
		return &a.other
	}
}

func (a *AuditFile) size() int64 {
	return a.credential.used + a.destination.used + a.other.used
}

// AuditStatus reports both allowances in bytes and whether individual
// refusal events are being suppressed.
type AuditStatus struct {
	RefusalBytes        int64              `json:"refusalBytes"`
	RefusalLimit        int64              `json:"refusalLimit"`
	CredentialUseBytes  int64              `json:"credentialUseBytes"`
	CredentialUseLimit  int64              `json:"credentialUseLimit"`
	RefusalsSuppressed  bool               `json:"refusalsSuppressed"`
	DestinationRefusals AuditRefusalStatus `json:"destinationRefusals"`
	OtherRefusals       AuditRefusalStatus `json:"otherRefusals"`
}

// AuditRefusalStatus reports one refusal allowance.
type AuditRefusalStatus struct {
	Bytes      int64 `json:"bytes"`
	Limit      int64 `json:"limit"`
	Suppressed bool  `json:"suppressed"`
}

func (a *auditAllowance) status() AuditRefusalStatus {
	return AuditRefusalStatus{Bytes: a.used, Limit: a.limit, Suppressed: a.suppressed}
}

func (a *AuditFile) status() AuditStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	return AuditStatus{
		RefusalBytes:        a.destination.used + a.other.used,
		RefusalLimit:        AuditRefusalLimit,
		CredentialUseBytes:  a.credential.used,
		CredentialUseLimit:  AuditCredentialUseLimit,
		RefusalsSuppressed:  a.destination.suppressed || a.other.suppressed,
		DestinationRefusals: a.destination.status(),
		OtherRefusals:       a.other.status(),
	}
}

// readUsage runs while the opener holds the file lock. It accounts for every
// complete line and removes an interrupted append at the end of the file.
func (a *AuditFile) readUsage() error {
	reader := bufio.NewReader(a.file)
	for {
		line, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			if len(line) != 0 {
				return a.file.Truncate(a.size())
			}
			return nil
		}
		if err != nil {
			return err
		}
		var event struct {
			Version   int    `json:"version"`
			Event     string `json:"event"`
			Allowance string `json:"allowance"`
		}
		if err := json.Unmarshal(line, &event); err != nil || event.Event == "" {
			return errors.New("invalid credential broker audit event")
		}
		if event.Version != 0 && event.Version != auditVersion {
			return errors.New("unsupported credential broker audit event version")
		}
		allowance := a.allowance(event.Event, event.Allowance)
		allowance.used += int64(len(line))
		if event.Event == auditSuppressed {
			allowance.suppressed = true
		}
	}
}

func (a *AuditFile) record(event auditEvent) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.file == nil {
		return os.ErrClosed
	}
	allowance := a.allowance(event.Event, event.Allowance)
	event.Version = auditVersion
	event.At = time.Now().UTC()
	if allowance.suppressed {
		allowance.summary.add(event)
		return nil
	}

	line, err := auditLine(event)
	if err != nil {
		return err
	}

	if allowance.name != "" && allowance.used+int64(len(line)) > allowance.limit-refusalSummaryReserve {
		scope := event.refusedScope()
		marker, err := auditLine(auditEvent{
			Version: auditVersion, At: event.At, Event: auditSuppressed, Allowance: allowance.name,
			Host: scope.Host, Organisation: scope.Organisation,
		})
		if err != nil {
			return err
		}
		if err := a.appendLine(marker, allowance); err != nil {
			return err
		}
		allowance.suppressed = true
		allowance.summary.add(event)
		return nil
	}
	return a.appendLine(line, allowance)
}

func (a *AuditFile) flushSummaries() error {
	return errors.Join(a.writeSuppressionSummary(&a.destination), a.writeSuppressionSummary(&a.other))
}

var errAuditArchiveExists = errors.New("move the previous credential broker audit file aside before rotating")

func (a *AuditFile) rotate() (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.file == nil {
		return "", os.ErrClosed
	}
	if err := a.flushSummaries(); err != nil {
		return "", err
	}
	next, archive, err := rotateAuditFile(a.file, a.path)
	if err != nil {
		return "", err
	}
	a.file.Close()
	a.file = next
	for _, allowance := range []*auditAllowance{&a.credential, &a.destination, &a.other} {
		allowance.used = 0
		allowance.suppressed = false
		allowance.summary = refusalSummary{}
	}
	return archive, nil
}

func auditLine(event any) ([]byte, error) {
	data, err := json.Marshal(event)
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func (a *AuditFile) appendLine(line []byte, allowance *auditAllowance) error {
	size := a.size()
	length := int64(len(line))
	if length > allowance.limit-allowance.used || length > AuditFileLimit-size {
		return errors.New("the credential broker audit allowance is full")
	}
	n, err := a.file.Write(line)
	if n == len(line) && err == nil {
		allowance.used += length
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

func (a *AuditFile) writeSuppressionSummary(allowance *auditAllowance) error {
	if allowance.summary.Count == 0 {
		return nil
	}
	line, err := auditLine(struct {
		Version   int       `json:"version"`
		At        time.Time `json:"at"`
		Event     string    `json:"event"`
		Allowance string    `json:"allowance"`
		refusalSummary
	}{Version: auditVersion, At: allowance.summary.Last, Event: auditSummary,
		Allowance: allowance.name, refusalSummary: allowance.summary})
	if err != nil {
		return err
	}
	if int64(len(line)) > allowance.limit-allowance.used || int64(len(line)) > AuditFileLimit-a.size() {
		// The existing marker still records suppression after the space
		// reserved for shutdown summaries has been spent.
		return nil
	}
	if err := a.appendLine(line, allowance); err != nil {
		return err
	}
	allowance.summary = refusalSummary{}
	return nil
}

// Close writes any pending summary that fits and releases the file lock.
func (a *AuditFile) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.file == nil {
		return nil
	}
	err := errors.Join(a.flushSummaries(), a.file.Close())
	a.file = nil
	return err
}
