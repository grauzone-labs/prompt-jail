package credentialbroker

import (
	"errors"
	"time"
)

// Only keep validated destinations, bounded even when every request is unique.
type blockedAudit struct {
	BlockedRequests    uint64               `json:"blockedRequests,omitempty"`
	RecentDestinations []blockedDestination `json:"recentDestinations,omitempty"`
}

type blockedDestination struct {
	Destination string `json:"destination"`
	Count       uint64 `json:"count"`
}

func (s *blockedAudit) add(event auditEvent) {
	s.BlockedRequests++
	destination := event.Destination
	if destination == "" {
		destination = event.Host
	}
	if destination == "" {
		return
	}
	// Keep the most recent eight distinct destinations. Counts for an
	// evicted destination start again if it returns.
	const limit = 8
	recent := s.RecentDestinations
	index := len(recent)
	entry := blockedDestination{Destination: destination, Count: 1}
	for i, previous := range recent {
		if previous.Destination == destination {
			entry.Count += previous.Count
			index = i
			break
		}
	}
	if index == len(recent) && len(recent) < limit {
		recent = append(recent, blockedDestination{})
	}
	copy(recent[1:], recent[:index])
	recent[0] = entry
	s.RecentDestinations = recent
}

// rotationSummary prepares the new file's initial records and byte counts
// under the writer lock. Only a successful rotation resets the live counts.
func (a *AuditFile) rotationSummary() ([]byte, AuditStatus, error) {
	usage := newAuditUsage()
	targets := usage.allowances()
	var data []byte
	for i, allowance := range a.usage.allowances() {
		if allowance.BlockedRequests == 0 {
			continue
		}
		line, err := allowance.summaryLine()
		if err != nil {
			return nil, AuditStatus{}, err
		}
		if int64(len(line)) > targets[i].Limit-auditMarkerReserve {
			return nil, AuditStatus{}, errAuditAllowanceFull
		}
		targets[i].Bytes = int64(len(line))
		data = append(data, line...)
	}
	return data, usage, nil
}

func (a auditAllowance) summaryLine() ([]byte, error) {
	return auditLine(auditEvent{
		Version: auditVersion, At: time.Now().UTC(), Event: auditCapacitySummary,
		Allowance: a.name, blockedAudit: a.blockedAudit,
	})
}

// saveBlockedCounts runs under the file lock during orderly shutdown.
// Repeated restarts with no rotation can eventually use up even the reserve.
func (a *AuditFile) saveBlockedCounts() error {
	var result error
	for _, allowance := range a.usage.allowances() {
		if allowance.BlockedRequests == 0 {
			continue
		}
		if a.problem != nil {
			return errors.Join(result, a.problem)
		}
		if !auditPathMatches(a.file, a.path) {
			return errors.Join(result, errAuditMoved)
		}
		line, err := allowance.summaryLine()
		if err == nil {
			err = a.appendLine(a.file, line, allowance.AuditAllowanceStatus)
		}
		result = errors.Join(result, err)
	}
	return result
}
