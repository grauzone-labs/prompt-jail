package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
)

const (
	// StatusRunning means at least one container of the sandbox is running.
	StatusRunning = "running"
	// StatusStopped means both containers are stopped.
	StatusStopped = "stopped"
	// StatusUnknown means prompt-jail could not verify the state of a sandbox.
	StatusUnknown = "unknown"

	// BusyIdentifierWarning applies to identifiers read before a failed lock attempt.
	BusyIdentifierWarning = "The identifier may be out of date."
)

// Listed pairs a sandbox record with its observed running state. A sandbox
// is running if either container runs. Unknown means prompt-jail could not
// verify the state of the recorded sandbox.
type Listed struct {
	Record
	Status         string         `json:"status"`
	StatusReason   string         `json:"status_reason,omitempty"`
	StatusDetail   string         `json:"status_detail,omitempty"`
	StatusMessage  string         `json:"status_message,omitempty"`
	AdapterProblem AdapterProblem `json:"adapter_problem,omitempty"`
	AdapterMessage string         `json:"adapter_message,omitempty"`
}

// Adapter availability is a local fact even if another problem prevents
// checking the sandbox. Never call an adapter with an invalid registration.
func (a Adapters) listEntry(record Record) (Listed, backend.Backend) {
	b, err := a.lookup(record.Backend)
	row := Listed{Record: record, Status: StatusUnknown}
	if err == nil {
		return row, b
	}
	row.StatusReason = ReasonAdapterUnavailable
	row.AdapterProblem = AdapterProblemOf(err)
	row.AdapterMessage = adapterDiagnostic(row.AdapterProblem, err)
	return row, nil
}

func (row *Listed) unverified(detail, message string) {
	// A lock problem can prevent a check, but it cannot change which
	// adapters this build provides. Keep both facts in the same row.
	if row.AdapterProblem == "" {
		row.StatusReason = ReasonStatusUnverified
	}
	row.StatusDetail, row.StatusMessage = detail, message
}

func (row *Listed) cancelledCheck() {
	row.unverified(DetailCheckSkipped, "Listing cancelled before status could be verified.")
}

func (row *Listed) checkStatus(ctx context.Context, deadline time.Time, b backend.Backend) {
	if err := ctx.Err(); errors.Is(err, context.Canceled) {
		row.cancelledCheck()
		return
	} else if err != nil || !time.Now().Before(deadline) {
		row.unverified(DetailCheckSkipped, fmt.Sprintf("The listing reached its %d-second limit before this check.", ListTimeout/time.Second))
		return
	}
	status, err := observeStatus(ctx, b, row.Record)
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		row.unverified(DetailCheckTimeout, "The status check timed out.")
	case errors.Is(err, context.Canceled):
		if errors.Is(ctx.Err(), context.Canceled) {
			row.cancelledCheck()
		} else {
			row.unverified(DetailBackendError, "The backend cancelled its status check.")
		}
	case errors.Is(err, backend.ErrNotFound):
		row.unverified(DetailNotFound, "")
	case errors.Is(err, backend.ErrIdentityMismatch):
		row.unverified(DetailIdentityMismatch, "")
	case err != nil:
		// observeStatus has already extracted the public diagnostic.
		failure, _ := errors.AsType[operationError](err)
		row.unverified(DetailBackendError, failure.diagnostic)
	case status.Running:
		row.Status = StatusRunning
	default:
		row.Status = StatusStopped
	}
}

// Listing includes the readable sandbox records and issues with skipped records.
type Listing struct {
	Sandboxes       []Listed
	RecordErrors    []RecordError
	HasRecordBackup bool
}

// List reports status without starting anything. A store failure prevents
// listing. Individual failures go in RecordErrors, even if no record loads.
// Cancellation returns the records read so far alongside the context error.
func (l Lifecycle) List(ctx context.Context) (Listing, error) {
	if err := ctx.Err(); err != nil {
		return Listing{}, err
	}
	root, err := openStateRoot(l.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return Listing{Sandboxes: []Listed{}}, nil
	}
	if err != nil {
		return Listing{}, err
	}
	defer root.Close()
	scan, err := scanRecords(ctx, root, recordPrefix)
	if err != nil && ctx.Err() == nil {
		return Listing{}, err
	}
	listing := Listing{
		Sandboxes:       make([]Listed, 0, len(scan.records)),
		RecordErrors:    scan.problems,
		HasRecordBackup: scan.hasRecordBackup,
	}
	// Keep the total wait independent of the number of unresponsive
	// sandboxes. A slow backend must not hide the remaining local records.
	checks, cancel := context.WithTimeout(ctx, ListTimeout)
	deadline, _ := checks.Deadline()
	defer cancel()
	probe := lockProbe{root: root}
	defer probe.close()
	for _, record := range scan.records {
		var lockErr error
		if ctx.Err() == nil {
			var problem *RecordError
			record, problem, lockErr = probe.refreshRecord(record)
			if problem != nil {
				listing.skipRecord(*problem, lockErr)
				continue
			}
		}
		listed, b := l.Adapters.listEntry(record)
		if ctx.Err() != nil {
			listed.cancelledCheck()
		} else if lockErr != nil {
			if errors.Is(lockErr, ErrBusy) {
				listed.unverified(DetailBusy, "The lock is busy.")
			} else {
				listed.unverified(DetailLockError, lockDiagnostic(lockErr))
			}
		} else if b != nil {
			listed.checkStatus(checks, deadline, b)
		}
		listing.Sandboxes = append(listing.Sandboxes, listed)
	}
	return listing, ctx.Err()
}

// A concurrent deletion normally just removes a row. If releasing the
// lock failed too, report the change without reviving the deleted sandbox.
func (listing *Listing) skipRecord(problem RecordError, releaseErr error) {
	if errors.Is(problem, fs.ErrNotExist) {
		if releaseErr == nil {
			return
		}
		problem = RecordError{
			Path: problem.Path, Kind: RecordChanged, cause: problem.cause,
			Message: "the record disappeared during the listing",
		}
	}
	problem.releaseErr = releaseErr
	listing.RecordErrors = append(listing.RecordErrors, problem)
}

// An earlier backend check may have taken seconds. Refresh the identifier
// under a shared lock, releasing it before contacting the backend. If the
// lock is busy or unsafe, retain the scanned row and skip its status check.
func (p *lockProbe) refreshRecord(scanned Record) (record Record, problem *RecordError, lockErr error) {
	if err := p.acquire(scanned.Name); err != nil || p.file == nil {
		return scanned, nil, err
	}
	record, problem = readRecord(p.root, scanned.Name)
	return record, problem, p.release(scanned.Name)
}
