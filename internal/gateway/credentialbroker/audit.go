package credentialbroker

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/grauzone-labs/prompt-jail/internal/gateway/audit"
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
	auditCredentialResult   = "git-credential-result"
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
	errAuditAllowanceFull = errors.New("the credential broker audit allowance is full")
	errAuditUnreadable    = errors.New("the credential broker audit file cannot be read")
	errAuditSyncFailed    = errors.New("the credential broker could not sync the audit file to disk")
	errAuditDirectorySync = errors.New("the credential broker could not sync the audit directory to disk")
	errAuditRepairFailed  = errors.New("the credential broker could not roll back an incomplete audit write")
	errAuditMoved         = errors.New("the credential broker audit file was moved or deleted. Keep the gateway running. Restore the original file or run broker rotate-audit with the configured path vacant")
	errRecoveryPending    = errors.New("an interrupted rotation left a .next or .recovery file. Preserve and move it aside before rotating")
)

type auditEvent struct {
	Version     int            `json:"version"`
	At          time.Time      `json:"at"`
	Event       string         `json:"event"`
	Allowance   string         `json:"allowance,omitempty"`
	Provider    string         `json:"provider,omitempty"`
	Host        string         `json:"host,omitempty"`
	Destination string         `json:"destination,omitempty"`
	Operation   string         `json:"operation,omitempty"`
	RequestID   string         `json:"requestId,omitempty"`
	Result      ProviderResult `json:"result,omitempty"`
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

// OpenAudit opens one gateway's private audit file for append. The writer
// refuses events that would exceed AuditFileLimit and retains existing records.
func OpenAudit(path string, warnings io.Writer) (*AuditFile, error) {
	file, err := audit.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, errAuditUnreadable
	}
	writer := &AuditFile{
		file:     file,
		path:     path,
		warnings: warnings,
		usage:    newAuditUsage(),
	}
	if info.Size() > AuditFileLimit || writer.readUsage() != nil {
		writer.problem = errAuditUnreadable
	} else if err := audit.SyncDirectory(path); err != nil {
		writer.directorySyncPending = true
	}
	if writer.problem == nil {
		for _, allowance := range writer.usage.allowances() {
			if allowance.Exhausted || allowance.Bytes > allowance.Limit-auditMarkerReserve {
				count, err := audit.LoadCount(file, allowance.name, allowance.Bytes)
				allowance.Exhausted = allowance.Exhausted || count > 0
				allowance.BlockedRequests = count
				allowance.CountSyncFailed = err != nil
			}
		}
	}
	if warnings != nil {
		status := writer.status()
		status.WriteWarnings(warnings)
		writer.warned = writer.faults(status.Moved)
	}
	return writer, nil
}

// AuditStatus reports the allowances for each class of Git events.
type AuditStatus struct {
	DirectorySyncPending bool                 `json:"directorySyncPending,omitempty"`
	Moved                bool                 `json:"moved"`
	ArchivePending       bool                 `json:"archivePending"`
	RecoveryPending      bool                 `json:"recoveryPending,omitempty"`
	ArchiveCheckFailed   bool                 `json:"archiveCheckFailed,omitempty"`
	Problem              string               `json:"problem,omitempty"`
	CredentialUse        AuditAllowanceStatus `json:"credentialUse"`
	DestinationRefusals  AuditAllowanceStatus `json:"destinationRefusals"`
	OtherRefusals        AuditAllowanceStatus `json:"otherRefusals"`
}

// AuditAllowanceStatus reports space used, its limit and whether a record
// failed to fit. An exhausted allowance requires rotation before use resumes.
type AuditAllowanceStatus struct {
	Bytes           int64 `json:"bytes"`
	Limit           int64 `json:"limit"`
	Exhausted       bool  `json:"exhausted"`
	CountSyncFailed bool  `json:"countSyncFailed,omitempty"`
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

func (s *AuditStatus) checkArchive(path string) {
	archive, recovery, err := audit.Pending(path)
	s.ArchivePending = archive
	s.RecoveryPending = recovery
	s.ArchiveCheckFailed = err != nil
}

func (s AuditStatus) rotationHint() string {
	if s.ArchiveCheckFailed {
		return "Check access to the audit directory before rotating."
	}
	if s.RecoveryPending {
		return "Preserve the unfinished rotation files before rotating."
	}
	if s.ArchivePending {
		return "Collect and move the .previous archive aside, then run broker rotate-audit."
	}
	return "Run broker rotate-audit."
}

func writeWarning(w io.Writer, message string) {
	fmt.Fprintf(w, "prompt-jail-gateway: warning: %s\n", message)
}

func (a auditAllowance) displayName() string {
	return strings.ReplaceAll(a.name, "-", " ")
}

// WriteWarnings gives the same recovery guidance at startup and on status.
func (s AuditStatus) WriteWarnings(w io.Writer) {
	warn := func(message string) { writeWarning(w, message) }
	if s.RecoveryPending {
		warn(errRecoveryPending.Error())
	}
	if s.ArchiveCheckFailed {
		warn("cannot check for an audit archive. Check the audit directory permissions.")
	}
	if s.Problem != "" {
		warn(s.Problem + ". " + s.rotationHint())
	}
	if s.DirectorySyncPending {
		warn("Git is unavailable until the audit directory can be synced to disk.")
	}
	if s.Moved {
		warn(errAuditMoved.Error())
	}
	for _, allowance := range s.allowances() {
		if allowance.CountSyncFailed {
			warn(allowance.countWarning())
		}
		if warning := allowance.warning(s); warning != "" {
			warn(warning)
		}
	}
}

func (a auditAllowance) warning(s AuditStatus) string {
	name := a.displayName()
	switch a.capacity() {
	case auditNearlyFull:
		return fmt.Sprintf("the audit allowance for %s is at least 80%% used. %d bytes remain before the reserve. %s", name, max(0, a.Limit-a.Bytes-auditMarkerReserve), s.rotationHint())
	case auditFull:
		return fmt.Sprintf("the audit allowance for %s is full. %s", name, s.rotationHint())
	default:
		return ""
	}
}

func (a *AuditFile) allowance(event auditEvent) (auditAllowance, bool) {
	var name string
	switch event.Event {
	case auditCredentialUse, auditCredentialResult:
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
	status.Moved = a.file != nil && !audit.Matches(a.file, a.path)
	status.checkArchive(a.path)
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

func (a *AuditFile) faults(moved bool) auditFaults {
	return auditFaults{a.problem, moved, a.directorySyncPending}
}

// Call under the writer lock. Emit only new faults, never request details.
func (a *AuditFile) warnChanges(moved bool) {
	if a.warnings == nil {
		return
	}
	current := a.faults(moved)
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
	warnings.checkArchive(a.path)
	a.warned = current
	warnings.WriteWarnings(a.warnings)
}

func (a *AuditFile) ready(moved bool) error {
	if a.problem != nil {
		return a.problem
	}
	if moved {
		return audit.ErrMoved
	}
	return a.retryDirectorySync(audit.SyncDirectory)
}

func (a *AuditFile) record(event auditEvent) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.file == nil {
		return os.ErrClosed
	}
	moved := !audit.Matches(a.file, a.path)
	defer a.warnChanges(moved)
	if err := a.ready(moved); err != nil {
		return err
	}
	allowance, ok := a.allowance(event)
	if !ok {
		return errors.New("unrecognised credential broker audit event")
	}
	if allowance.Exhausted {
		if event.Event == auditCredentialResult {
			return errAuditAllowanceFull
		}
		return a.checkpointBlockedRequest(allowance, event)
	}
	if a.warnings != nil {
		capacity := allowance.capacity()
		defer func() {
			if allowance.capacity() != capacity {
				var status AuditStatus
				status.checkArchive(a.path)
				writeWarning(a.warnings, allowance.warning(status))
			}
		}()
	}

	event.Version = auditVersion
	if event.At.IsZero() {
		event.At = time.Now().UTC()
	}
	line, err := auditLine(event)
	if err != nil {
		return err
	}
	if int64(len(line)) <= allowance.Limit-allowance.Bytes-auditMarkerReserve {
		return a.appendLine(a.file, line, allowance.AuditAllowanceStatus)
	}

	// An optional result must never mark a successful request as blocked
	// or consume the space reserved for the next capacity marker.
	if event.Event == auditCredentialResult {
		return errAuditAllowanceFull
	}
	marker, err := auditLine(auditEvent{
		Version: auditVersion, At: event.At, Event: auditAllowanceFull, Allowance: allowance.name,
	})
	if err != nil {
		return errors.Join(errAuditAllowanceFull, err)
	}
	if err := a.appendLine(a.file, marker, allowance.AuditAllowanceStatus); err != nil && !errors.Is(err, errAuditAllowanceFull) {
		return errors.Join(errAuditAllowanceFull, err)
	}
	allowance.Exhausted = true
	return a.checkpointBlockedRequest(allowance, event)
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
	next, archive, err := audit.Rotate(a.file, a.path, summary, AuditFileLimit)
	if next == nil {
		a.warnChanges(!audit.Matches(a.file, a.path))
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

func auditLine(event auditEvent) ([]byte, error) {
	data, err := json.Marshal(event)
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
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
