package credentialbroker

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// AuditFileLimit is the largest active audit file the broker writes.
	AuditFileLimit = 16 << 20
	// AuditDestinationRefusalLimit is reserved for valid Git requests outside the configured scope.
	AuditDestinationRefusalLimit = 3 << 20
	// AuditOtherRefusalLimit covers malformed requests and requests without a token.
	AuditOtherRefusalLimit = 1 << 20
	// AuditCredentialUseLimit is the space reserved for credential use.
	AuditCredentialUseLimit = AuditFileLimit - AuditDestinationRefusalLimit - AuditOtherRefusalLimit
)

const (
	auditVersion            = 1
	auditCredentialUse      = "git-credential-use"
	auditDestinationRefusal = "git-refused-destination"
	auditInvalidRequest     = "git-refused-invalid"
	auditMissingToken       = "git-refused-missing-token"
	auditAllowanceFull      = "git-audit-allowance-full"
	auditCapacitySummary    = "git-audit-capacity-summary"

	credentialUse       = "credential-use"
	destinationRefusals = "destination-refusals"
	otherRefusals       = "other-refusals"

	// Reserve a capacity marker and a shutdown summary, including up to
	// eight validated Git URLs, in each allowance.
	auditMarkerReserve = 16 << 10
)

var (
	errAuditAllowanceFull     = errors.New("the credential broker audit allowance is full")
	errAuditArchiveExists     = errors.New("move the previous credential broker audit file aside before rotating")
	errAuditDirectoryReadOnly = errors.New("the credential broker audit directory must be writable by the gateway user to rotate the file")
	errAuditUnreadable        = errors.New("the credential broker audit file cannot be read")
	errAuditSyncFailed        = errors.New("the credential broker could not sync the audit file to disk")
	errAuditDirectorySync     = errors.New("the credential broker could not sync the audit directory to disk")
	errAuditRepairFailed      = errors.New("the credential broker could not roll back an incomplete audit write")
	errAuditMoved             = errors.New("the credential broker audit file was moved or deleted. Restore the original file to resume Git, or run broker rotate-audit with the configured path vacant")
)

type auditEvent struct {
	Version     int       `json:"version"`
	At          time.Time `json:"at"`
	Event       string    `json:"event"`
	Allowance   string    `json:"allowance,omitempty"`
	Provider    string    `json:"provider,omitempty"`
	Host        string    `json:"host,omitempty"`
	Destination string    `json:"destination,omitempty"`
	Operation   string    `json:"operation,omitempty"`
	blockedAudit
}

// AuditFile appends Git events to a gateway-owned file. Manual rotation
// preserves the previous file and resets the allowances while the gateway runs.
type AuditFile struct {
	mu                   sync.Mutex
	file                 *os.File
	path                 string
	warnings             io.Writer
	problem              error
	directorySyncPending bool
	usage                AuditStatus
	warned               auditFaults
}

// AuditStatus reports the allowances for each class of Git events.
type AuditStatus struct {
	DirectorySyncPending bool                 `json:"directorySyncPending,omitempty"`
	Moved                bool                 `json:"moved"`
	ArchivePending       bool                 `json:"archivePending"`
	Problem              string               `json:"problem,omitempty"`
	CredentialUse        AuditAllowanceStatus `json:"credentialUse"`
	DestinationRefusals  AuditAllowanceStatus `json:"destinationRefusals"`
	OtherRefusals        AuditAllowanceStatus `json:"otherRefusals"`
}

// AuditAllowanceStatus reports space used, its limit and whether a record
// failed to fit. An exhausted allowance requires rotation before use resumes.
type AuditAllowanceStatus struct {
	Bytes     int64 `json:"bytes"`
	Limit     int64 `json:"limit"`
	Exhausted bool  `json:"exhausted"`
	blockedAudit
}

type auditCapacity uint8

const (
	auditAvailable auditCapacity = iota
	auditNearlyFull
	auditFull
)

func (s AuditAllowanceStatus) capacity() auditCapacity {
	if s.Exhausted {
		return auditFull
	}
	if s.Limit > 0 && s.Bytes >= s.Limit*4/5 {
		return auditNearlyFull
	}
	return auditAvailable
}

func newAuditUsage() AuditStatus {
	return AuditStatus{
		CredentialUse:       AuditAllowanceStatus{Limit: AuditCredentialUseLimit},
		DestinationRefusals: AuditAllowanceStatus{Limit: AuditDestinationRefusalLimit},
		OtherRefusals:       AuditAllowanceStatus{Limit: AuditOtherRefusalLimit},
	}
}

type auditAllowance struct {
	name string
	*AuditAllowanceStatus
}

// Keep event names, status fields and operator warnings paired.
func (s *AuditStatus) allowances() [3]auditAllowance {
	return [3]auditAllowance{
		{credentialUse, &s.CredentialUse},
		{destinationRefusals, &s.DestinationRefusals},
		{otherRefusals, &s.OtherRefusals},
	}
}

// WriteWarnings gives the same recovery guidance at startup and on status.
func (s AuditStatus) WriteWarnings(w io.Writer) {
	warn := func(message string) {
		fmt.Fprintf(w, "prompt-jail-gateway: warning: %s\n", message)
	}
	if s.Problem != "" {
		warn(s.Problem + ". Run broker rotate-audit to preserve the file and resume.")
	}
	if s.DirectorySyncPending {
		warn("Git is unavailable until the audit directory can be synced to disk.")
	}
	if s.Moved {
		warn(errAuditMoved.Error())
	}
	for _, allowance := range s.allowances() {
		if warning := allowance.warning(); warning != "" {
			warn(warning)
		}
	}
}

func (a auditAllowance) warning() string {
	name := strings.ReplaceAll(a.name, "-", " ")
	switch a.capacity() {
	case auditNearlyFull:
		return fmt.Sprintf("the audit allowance for %s is at least 80%% used. Plan a rotation before it fills.", name)
	case auditFull:
		return fmt.Sprintf("the audit allowance for %s is full. Run broker rotate-audit to resume.", name)
	default:
		return ""
	}
}

func (a *AuditFile) allowance(event auditEvent) (auditAllowance, bool) {
	var name string
	switch event.Event {
	case auditCredentialUse:
		name = credentialUse
	case auditDestinationRefusal:
		name = destinationRefusals
	case auditInvalidRequest, auditMissingToken:
		name = otherRefusals
	case auditAllowanceFull, auditCapacitySummary:
		name = event.Allowance
	}
	for _, allowance := range a.usage.allowances() {
		if allowance.name == name {
			return allowance, true
		}
	}
	return auditAllowance{}, false
}

func (a *AuditFile) size() int64 {
	var size int64
	for _, allowance := range a.usage.allowances() {
		size += allowance.Bytes
	}
	return size
}

func (a *AuditFile) status() AuditStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	status := a.usage
	for _, allowance := range status.allowances() {
		allowance.RecentDestinations = slices.Clone(allowance.RecentDestinations)
	}
	status.DirectorySyncPending = a.directorySyncPending
	status.Moved = a.file != nil && !auditPathMatches(a.file, a.path)
	_, archiveErr := os.Lstat(a.path + ".previous")
	status.ArchivePending = !errors.Is(archiveErr, os.ErrNotExist)
	if a.problem != nil {
		status.Problem = a.problem.Error()
	}
	return status
}

// readUsage runs while the opener holds the file lock. It accounts for every
// complete line and removes an interrupted append at the end of the file.
func (a *AuditFile) readUsage() error {
	reader := bufio.NewReader(a.file)
	for {
		line, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			if len(line) != 0 {
				if err := a.file.Truncate(a.size()); err != nil {
					return err
				}
				return a.file.Sync()
			}
			return nil
		}
		if err != nil {
			return err
		}
		var event auditEvent
		if err := json.Unmarshal(line, &event); err != nil || event.Version != auditVersion {
			return errors.New("invalid or unsupported credential broker audit event")
		}
		allowance, ok := a.allowance(event)
		if !ok {
			return errors.New("unrecognised credential broker audit event")
		}
		allowance.Bytes += int64(len(line))
		allowance.Exhausted = allowance.Exhausted || event.Event == auditAllowanceFull
	}
}

type auditFaults struct {
	problem        error
	moved, pending bool
}

// Call under the writer lock. Emit only new faults, never request details.
func (a *AuditFile) warnChanges(moved bool) {
	if a.warnings == nil {
		return
	}
	current := auditFaults{a.problem, moved, a.directorySyncPending}
	if current == a.warned {
		return
	}
	warnings := AuditStatus{
		Moved:                moved && !a.warned.moved,
		DirectorySyncPending: current.pending && !a.warned.pending,
	}
	if a.problem != nil && a.problem != a.warned.problem {
		warnings.Problem = a.problem.Error()
	}
	a.warned = current
	warnings.WriteWarnings(a.warnings)
}

func (a *AuditFile) record(event auditEvent) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.file == nil {
		return os.ErrClosed
	}
	moved := !auditPathMatches(a.file, a.path)
	defer a.warnChanges(moved)
	if a.problem != nil {
		return a.problem
	}
	if moved {
		return errAuditMoved
	}
	if err := a.retryDirectorySync(syncAuditDirectory); err != nil {
		return err
	}
	allowance, ok := a.allowance(event)
	if !ok {
		return errors.New("unrecognised credential broker audit event")
	}
	if allowance.Exhausted {
		allowance.blockedAudit.add(event)
		return errAuditAllowanceFull
	}
	if a.warnings != nil {
		capacity := allowance.capacity()
		defer func() {
			if allowance.capacity() != capacity {
				fmt.Fprintf(a.warnings, "prompt-jail-gateway: warning: %s\n", allowance.warning())
			}
		}()
	}

	event.Version = auditVersion
	event.At = time.Now().UTC()
	line, err := auditLine(event)
	if err != nil {
		return err
	}
	if int64(len(line)) <= allowance.Limit-allowance.Bytes-auditMarkerReserve {
		return a.appendLine(a.file, line, allowance.AuditAllowanceStatus)
	}

	allowance.Exhausted = true
	allowance.blockedAudit.add(event)
	marker, err := auditLine(auditEvent{
		Version: auditVersion, At: event.At, Event: auditAllowanceFull, Allowance: allowance.name,
	})
	if err != nil {
		return errors.Join(errAuditAllowanceFull, err)
	}
	return errors.Join(errAuditAllowanceFull, a.appendLine(a.file, marker, allowance.AuditAllowanceStatus))
}

func (a *AuditFile) rotate() (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.file == nil {
		return "", os.ErrClosed
	}
	summary, usage, err := a.rotationSummary()
	if err != nil {
		return "", err
	}
	next, archive, err := rotateAuditFile(a.file, a.path, summary)
	if next == nil {
		a.warnChanges(!auditPathMatches(a.file, a.path))
		return "", err
	}
	a.file.Close()
	a.file = next
	a.problem = nil
	a.directorySyncPending = err != nil
	a.usage = usage
	a.warnChanges(false)
	return archive, err
}

func (a *AuditFile) retryDirectorySync(syncDirectory func(string) error) error {
	if !a.directorySyncPending {
		return nil
	}
	if err := syncDirectory(a.path); err != nil {
		return errors.Join(errAuditDirectorySync, err)
	}
	a.directorySyncPending = false
	return nil
}

func syncAuditDirectory(path string) error {
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func auditLine(event auditEvent) ([]byte, error) {
	data, err := json.Marshal(event)
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func auditPathMatches(current *os.File, path string) bool {
	info, err := os.Lstat(path)
	opened, statErr := current.Stat()
	return err == nil && statErr == nil && os.SameFile(info, opened)
}

type auditAppender interface {
	io.Writer
	Sync() error
	Truncate(int64) error
}

func (a *AuditFile) appendLine(file auditAppender, line []byte, allowance *AuditAllowanceStatus) error {
	size := a.size()
	length := int64(len(line))
	if length > allowance.Limit-allowance.Bytes || length > AuditFileLimit-size {
		return errAuditAllowanceFull
	}
	n, err := file.Write(line)
	if n == len(line) && err == nil {
		err = file.Sync()
		if err == nil {
			allowance.Bytes += length
			return nil
		}
		a.problem = errAuditSyncFailed
	}
	if err == nil {
		err = io.ErrShortWrite
	}
	if n > 0 {
		// Keep an interrupted append from leaving an incomplete JSON line.
		repairErr := file.Truncate(size)
		if repairErr == nil {
			repairErr = file.Sync()
		}
		if repairErr != nil && a.problem == nil {
			a.problem = errAuditRepairFailed
		}
		return errors.Join(err, repairErr)
	}
	return err
}

// Close releases the audit file and its lock.
func (a *AuditFile) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.file == nil {
		return nil
	}
	err := errors.Join(a.saveBlockedCounts(), a.file.Sync(), a.file.Close())
	a.file = nil
	return err
}
