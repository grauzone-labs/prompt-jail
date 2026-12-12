package cli

import (
	"fmt"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/grauzone-labs/prompt-jail/internal/sandbox"
	"github.com/grauzone-labs/prompt-jail/internal/terminal"
)

func (s sandboxCommands) newListCommand(o *globalOptions) *cobra.Command {
	var references bool
	cmd := readOnly(&cobra.Command{
		Use:   "list [options]",
		Short: "List sandboxes recorded on this workstation",
		Long: fmt.Sprintf(`List recorded sandboxes without starting them.
A sandbox has an agent container and a gateway container.
  "running"  At least one container runs.
  "stopped"  Both containers are stopped.
  "unknown"  The adapter is unavailable or prompt-jail could not verify status.
If a status is unknown, read the advice after the rows in "prompt-jail list".
Checks take up to %d seconds each and %d seconds in total.
On exit 0, check JSON "record_errors" for skipped records or volume references.
If every record or every requested volume reference fails to load, list exits 1.`, sandbox.StatusTimeout/time.Second, sandbox.ListTimeout/time.Second),
		Example: `  prompt-jail list
  prompt-jail list --output json
  prompt-jail list --volume-references`,
		Args: noArguments,
		RunE: func(cmd *cobra.Command, args []string) error {
			lifecycle, err := s.lifecycle()
			if err != nil {
				return storeFailure(err, references)
			}
			ctx, cancel := lifecycleSignalContext(cmd.Context())
			defer cancel()
			result := sandboxListResult{stateDir: lifecycle.Dir}
			if references {
				var records []sandbox.Record
				records, result.RecordErrors, err = lifecycle.VolumeReferences(ctx)
				result.VolumeReferences = make([]volumeReference, 0, len(records))
				for _, record := range records {
					path := filepath.Join(lifecycle.Dir, record.VolumeReferenceFile())
					result.VolumeReferences = append(result.VolumeReferences, volumeReference{Record: record, Path: path})
				}
			} else {
				var listing sandbox.Listing
				listing, err = lifecycle.List(ctx)
				result.Sandboxes = listing.Sandboxes
				result.RecordErrors = listing.RecordErrors
				result.hasRecordBackup = listing.HasRecordBackup
			}
			if err != nil && ctx.Err() == nil {
				return storeFailure(err, references)
			}
			hasRows := len(result.Sandboxes)+len(result.VolumeReferences) > 0
			cancelled := ctx.Err() != nil
			jsonReport := hasRows && !cancelled && o.output == formatJSON
			if jsonReport && !references {
				result.Sandboxes = listRows(result.Sandboxes)
			}
			if jsonReport {
				problems := result.RecordErrors
				result.RecordErrors = make([]sandbox.RecordError, len(problems))
				for i, problem := range problems {
					message := strings.Join(problem.ListingDetails(), " ")
					problem.Message = sandbox.DiagnosticSentence(message)
					result.RecordErrors[i] = problem
				}
				result.RecordAdvice = result.jsonRecordAdvice()
			}
			if cancelled || (!hasRows && len(result.RecordErrors) > 0) {
				cause := result.failure(cancelled)
				if !hasRows && len(result.RecordErrors) == 0 {
					return cause
				}
				return printFailedReport(cmd.ErrOrStderr(), result, cause)
			}
			warnRelativeStateHome(cmd, lifecycle.Dir)
			return o.print(cmd.OutOrStdout(), result)
		},
	})
	// Resolve the path only for an explicit help request. StateDir reads
	// environment settings without opening or creating the store.
	showHelp := cmd.HelpFunc()
	cmd.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		showHelp(cmd, args)
		out := cmd.OutOrStdout()
		if dir, err := s.stateDir(); err == nil {
			fmt.Fprintf(out, "\nState directory for this command\n  %s\n", terminal.Line(dir))
		} else {
			fmt.Fprintf(out, "\nState directory unavailable. Set %s to an absolute path.\n", sandbox.StateHomeVariable())
		}
		fmt.Fprintln(out, statePathHelp)
		fmt.Fprintln(out, backendHelp)
		fmt.Fprintln(out, listingFailureHelp)
		fmt.Fprintln(out, statusHelp)
	})
	cmd.Flags().BoolVar(&references, "volume-references", false, `List saved label values (JSON "volume_references")`)
	return cmd
}

const nameLabelHelp = "The name label is the sandbox name the backend stores. It must match NAME."
const waitForChange = "Wait for the other command to finish."

func lockMessage(row sandbox.Listed) string {
	return row.StatusMessage + " " + stateLocationAdvice + "."
}

// listRows adds commands only to local diagnostics for JSON, leaving the original
// listing and any messages supplied by the backend untouched.
func listRows(rows []sandbox.Listed) []sandbox.Listed {
	result := make([]sandbox.Listed, len(rows))
	for i, row := range rows {
		switch row.StatusDetail {
		case sandbox.DetailBusy:
			row.StatusMessage += " " + waitForChange + " " + sandbox.BusyIdentifierWarning + " " + refreshIdentifier
		case sandbox.DetailLockError:
			row.StatusMessage = lockMessage(row)
		case sandbox.DetailBackendError:
			if row.StatusMessage == "" {
				row.StatusMessage = sandbox.NoPublicDiagnostic
			}
		}
		if steps := listAdapterSteps(row); len(steps) != 0 {
			row.AdapterMessage += " " + strings.Join(steps, " ")
		}
		result[i] = row
	}
	return result
}

type volumeReference struct {
	sandbox.Record
	Path string `json:"path"`
}

type sandboxListResult struct {
	stateDir         string
	hasRecordBackup  bool
	Sandboxes        []sandbox.Listed      `json:"sandboxes,omitzero"`
	VolumeReferences []volumeReference     `json:"volume_references,omitzero"`
	RecordErrors     []sandbox.RecordError `json:"record_errors,omitempty"`
	RecordAdvice     string                `json:"record_advice,omitempty"`
}

// A listing covers either active records or volume references. All damaged
// files in that listing share one set of steps, even on a failed listing.
func (r sandboxListResult) damagedRecord() *sandbox.RecordError {
	for i := range r.RecordErrors {
		if r.RecordErrors[i].Kind == sandbox.RecordDamaged {
			return &r.RecordErrors[i]
		}
	}
	return nil
}

func (r sandboxListResult) jsonRecordAdvice() string {
	problem := r.damagedRecord()
	if problem == nil {
		return ""
	}
	return fmt.Sprintf("Follow these steps for files with kind %q. %s", problem.Kind, strings.Join(problem.RepairSteps(), " "))
}

func storeFailure(err error, references bool) error {
	subject, _ := listSubject(references)
	return fmt.Errorf("[%s] could not list %s: %w", sandbox.StoreFailureCode(err), subject, sandbox.PunctuateError(err))
}

func listSubject(references bool) (subject, command string) {
	if references {
		return "volume references", "prompt-jail list --volume-references"
	}
	return "sandbox records", "prompt-jail list"
}

func (r sandboxListResult) failure(cancelled bool) error {
	subject, command := listSubject(r.VolumeReferences != nil)
	if cancelled {
		return fmt.Errorf("[list_cancelled] listing cancelled. Run %q again to see the %s.", command, subject)
	}
	return fmt.Errorf("[no_readable_records] could not read any %s.", subject)
}

func (r sandboxListResult) text() string {
	var out strings.Builder
	table := tabwriter.NewWriter(&out, 0, 0, 2, ' ', 0)
	skipped := "Skipped sandbox records:"
	if r.VolumeReferences != nil {
		if len(r.VolumeReferences) == 0 && len(r.RecordErrors) == 0 {
			return fmt.Sprintf("No volume references are saved in %q.", r.stateDir)
		}
		skipped = "Skipped volume references:"
		if len(r.VolumeReferences) > 0 {
			fmt.Fprintln(table, "NAME\tIDENTIFIER\tBACKEND\tREFERENCE FILE")
		}
		for _, ref := range r.VolumeReferences {
			fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", terminal.Line(string(ref.Name)), terminal.Line(string(ref.ID)), terminal.Line(ref.Backend), terminal.Line(ref.Path))
		}
	} else if len(r.Sandboxes) == 0 && len(r.RecordErrors) == 0 {
		message := fmt.Sprintf("No sandboxes are recorded in %q.", r.stateDir)
		if r.hasRecordBackup {
			message += "\n" + recordFilenameHelp
		}
		return message
	}
	var hints strings.Builder
	shared := sharedListHints{lockReasons: make(map[string]string)}
	busyRows := 0
	for _, row := range r.Sandboxes {
		if row.StatusDetail == sandbox.DetailBusy {
			busyRows++
		} else if row.AdapterProblem == sandbox.MissingAdapter {
			shared.missingAdapterLookups++
		}
	}
	shareWarning := busyRows > 1 && busyRows == len(r.Sandboxes)
	if shareWarning {
		fmt.Fprintln(&out, "All listed sandboxes are busy. Their identifiers may be out of date.")
	}
	if len(r.Sandboxes) > 0 {
		fmt.Fprintln(table, "NAME\tIDENTIFIER\tBACKEND\tSTATUS")
	}
	for _, detail := range []string{sandbox.DetailBusy, sandbox.DetailLockError} {
		if row, ok := commonLockFailure(r.Sandboxes, detail); ok {
			reason, advice := unverifiedStatusHint(row)
			fmt.Fprintf(&hints, "\nRows marked %q\n  %s\n", reason, advice)
			shared.lockReasons[detail] = reason
		}
	}
	if shared.missingAdapterLookups > 1 {
		fmt.Fprintln(&hints, "\n"+nameLabelHelp)
		if reason, busy := shared.lockReasons[sandbox.DetailBusy]; busy {
			fmt.Fprintf(&hints, "Skip rows marked %q until the lock is free.\n", reason)
		}
		fmt.Fprintf(&hints, "For each row marked %q, look up the identifier on the\nrecorded backend and verify the name label.\n", missingAdapterLabel)
		fmt.Fprintln(&hints, labelKeyAdvice)
	}
	for _, listed := range r.Sandboxes {
		name := terminal.Line(string(listed.Name))
		status := listed.Status
		if status == sandbox.StatusUnknown {
			reason, advice := shared.unknownStatusHint(listed)
			status += " (" + reason + ")"
			if advice != "" {
				fmt.Fprintf(&hints, "\n%s (%s)\n", name, reason)
				fmt.Fprintln(&hints, "  "+advice)
			}
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", name, terminal.Line(string(listed.ID)), terminal.Line(listed.Backend), status)
		if !shareWarning && listed.StatusDetail == sandbox.DetailBusy {
			fmt.Fprintln(table, "\t\t\t"+sandbox.BusyIdentifierWarning)
		}
	}
	table.Flush()
	out.WriteString(hints.String())
	if len(r.RecordErrors) > 0 {
		if out.Len() > 0 {
			out.WriteByte('\n')
		}
		fmt.Fprintln(&out, skipped)
		for _, problem := range r.RecordErrors {
			fmt.Fprintf(&out, "  %s: %q\n", problem.Label(), problem.Path)
			for _, detail := range problem.ListingDetails() {
				fmt.Fprintln(&out, "    "+sandbox.DiagnosticSentence(terminal.Line(detail)))
			}
		}
		if problem := r.damagedRecord(); problem != nil {
			fmt.Fprintf(&out, "\nFollow these steps for files marked %q.\n", problem.Label())
			for _, step := range problem.RepairSteps() {
				fmt.Fprintln(&out, "  "+terminal.Line(step))
			}
		}
	}
	return strings.TrimSuffix(out.String(), "\n")
}

// Compare lock diagnostics before terminal escaping. Different causes
// must stay with their respective names even if they look alike on screen.
func commonLockFailure(rows []sandbox.Listed, detail string) (sandbox.Listed, bool) {
	var first sandbox.Listed
	count := 0
	for _, row := range rows {
		if row.StatusDetail != detail {
			continue
		}
		if count == 0 {
			first = row
		} else if first.StatusMessage != row.StatusMessage {
			return sandbox.Listed{}, false
		}
		count++
	}
	// Even a single busy row needs the warning before any lookup advice.
	return first, count > 1 || (count == 1 && detail == sandbox.DetailBusy)
}

type sharedListHints struct {
	lockReasons           map[string]string
	missingAdapterLookups int
}

func (h sharedListHints) unknownStatusHint(listed sandbox.Listed) (reason, advice string) {
	if shared, ok := h.lockReasons[listed.StatusDetail]; ok {
		reason = shared
	} else if listed.StatusDetail != "" {
		reason, advice = unverifiedStatusHint(listed)
	}
	if listed.AdapterProblem == sandbox.MissingAdapter && h.missingAdapterLookups > 1 {
		if reason == "" {
			return missingAdapterLabel, advice
		}
		return missingAdapterLabel + ", " + reason, advice
	}
	hint := adapterHints[listed.AdapterProblem]
	if hint.label == "" {
		return reason, advice
	}
	steps := listAdapterSteps(listed)
	for i, lookup := range steps {
		steps[i] = terminal.Line(lookup)
	}
	step := strings.TrimSpace(hint.advice + "\n  " + strings.Join(steps, "\n  "))
	if reason == "" {
		return hint.label, step
	}
	if advice != "" {
		step += "\n  " + advice
	}
	return hint.label + ", " + reason, step
}

func unverifiedStatusHint(listed sandbox.Listed) (string, string) {
	switch listed.StatusDetail {
	case sandbox.DetailBusy:
		return "lock busy", waitForChange + "\n  " + refreshIdentifier
	case sandbox.DetailLockError:
		return "lock check failed", terminal.Line(lockMessage(listed))
	case sandbox.DetailNotFound:
		return "sandbox not found", fmt.Sprintf("If the sandbox is gone, run %q to clear its record. Confirm only if the identifier is still %q. Add --volumes only to remove its remaining volumes.", "prompt-jail delete "+terminal.Line(string(listed.Name)), terminal.Line(string(listed.ID)))
	case sandbox.DetailIdentityMismatch:
		return "identity mismatch", "Check the identity before making changes.\n" + identityAdvice
	case sandbox.DetailCheckTimeout:
		return "check timed out", `Check that the backend is responding, then run "prompt-jail list" again.`
	case sandbox.DetailCheckSkipped:
		return "check skipped", terminal.Line(listed.StatusMessage) + ` Run "prompt-jail list" again.`
	default:
		if listed.StatusMessage == "" {
			return "backend error", fmt.Sprintf(`The backend gave no details. Check access to %s and look up identifier %s in the backend logs. Run "prompt-jail list" again.`, terminal.Line(listed.Backend), terminal.Line(string(listed.ID)))
		}
		message := sentence(terminal.Line(listed.StatusMessage))
		return "backend error", "Backend report: " + message + ` After checking backend access, run "prompt-jail list" again.`
	}
}
