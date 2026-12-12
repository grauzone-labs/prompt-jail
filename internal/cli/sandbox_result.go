package cli

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
	"github.com/grauzone-labs/prompt-jail/internal/sandbox"
	"github.com/grauzone-labs/prompt-jail/internal/terminal"
)

const (
	createAction = "create"
	deleteAction = "delete"
)

type lifecycleResult struct {
	Action string `json:"action"`
	DryRun bool   `json:"dry_run"`
	sandbox.Record
	Status                        string                 `json:"status,omitempty"`
	SandboxDeleted                *bool                  `json:"sandbox_deleted,omitempty"`
	RetainedVolumesRemoved        bool                   `json:"retained_volumes_removed,omitempty"`
	BlockReason                   string                 `json:"block_reason,omitempty"`
	BlockCodes                    []string               `json:"block_codes,omitempty"`
	AdapterProblem                sandbox.AdapterProblem `json:"adapter_problem,omitempty"`
	HasVolumeReferences           bool                   `json:"has_volume_references,omitempty"`
	HasUnreadableVolumeReferences bool                   `json:"has_unreadable_volume_references,omitempty"`
	VolumeReferenceAdvice         string                 `json:"volume_reference_advice,omitempty"`
	RemoveVolumes                 *bool                  `json:"remove_volumes,omitempty"`
	VolumeReference               string                 `json:"volume_reference,omitempty"`
	BlockDetails                  []string               `json:"block_details,omitempty"`
}

// A volume policy applies only to delete. An omitted policy must never
// be taken as permission to suggest moving a record by hand.
func (r lifecycleResult) deleteOptions() (backend.DeleteOptions, bool) {
	if r.Action != deleteAction || r.RemoveVolumes == nil {
		return backend.DeleteOptions{}, false
	}
	return backend.DeleteOptions{RemoveVolumes: *r.RemoveVolumes}, true
}

func (r *lifecycleResult) setReferenceHints(hints sandbox.ReferenceHints) {
	r.HasVolumeReferences = hints.Readable
	r.HasUnreadableVolumeReferences = hints.Unreadable
	r.VolumeReferenceAdvice = ""
	if hints.Readable || hints.Unreadable {
		r.VolumeReferenceAdvice = referenceListHelp
	}
}

func (r lifecycleResult) referenceAdvice() []string {
	var lines []string
	if r.HasVolumeReferences {
		lines = append(lines, "Found saved label values for an earlier sandbox with this name.")
	}
	if r.HasUnreadableVolumeReferences {
		lines = append(lines, "Could not read one or more volume references for this name.")
	}
	if r.VolumeReferenceAdvice != "" {
		lines = append(lines, r.VolumeReferenceAdvice)
	}
	return lines
}

func (r lifecycleResult) referenceHint() string {
	lines := r.referenceAdvice()
	if len(lines) == 0 {
		return ""
	}
	separator := "\n"
	if r.BlockReason != "" {
		separator = "\n\n"
	}
	return separator + strings.Join(lines, "\n")
}

func (r lifecycleResult) text() string {
	target := terminal.Line(string(r.Name))
	if r.ID != "" {
		target += " (identifier " + terminal.Line(string(r.ID)) + ")"
	}
	if r.Backend != "" {
		target += " on backend " + terminal.Line(r.Backend)
	}
	if r.DryRun {
		if options, ok := r.deleteOptions(); ok {
			volumes := "keep volumes by default"
			if options.RemoveVolumes {
				volumes = "volume removal requested"
			}
			target += " (" + volumes + ")"
		}
		preview := fmt.Sprintf("Dry run: %s sandbox %s.", r.Action, target)
		if r.BlockReason != "" {
			preview += "\nCannot run now:\n  " + terminal.Line(r.BlockReason)
			for _, line := range r.BlockDetails {
				preview += "\n  " + terminal.Line(line)
			}
		}
		return preview + r.referenceHint()
	}
	if r.Action == createAction {
		start := "prompt-jail start " + terminal.Line(string(r.Name))
		return fmt.Sprintf("Created stopped sandbox %s. Run %q to start it.", target, start) + r.referenceHint()
	}
	if r.Action == deleteAction {
		deleted := r.SandboxDeleted != nil && *r.SandboxDeleted
		outcome := "Removed the record for sandbox " + target + "."
		if deleted {
			outcome = "Deleted sandbox " + target + " and removed its record."
		}
		if r.VolumeReference != "" {
			return fmt.Sprintf("%s Any volumes remain on the backend.\nSaved the label values in %q.", outcome, r.VolumeReference)
		}
		if r.RetainedVolumesRemoved {
			return outcome + " Removed the retained volumes."
		}
		if deleted {
			return outcome + " Removed any volumes it had."
		}
		return outcome + " The sandbox and its volumes are absent from the backend."
	}
	return fmt.Sprintf("Sandbox %s is %s.", target, r.Status)
}

// Keep independent checks and recovery steps separate in both output formats.
func (r lifecycleResult) describeBlockers(err error) (string, []string) {
	var both *sandbox.ChangeBlockers
	var conflict *sandbox.NameConflict
	var reason string
	var details []string
	if errors.As(err, &both) {
		reason = sentence(both.Adapter.Error())
		err = both.State
	}
	if errors.As(err, &conflict) {
		taken := fmt.Sprintf("Sandbox name %q is already reserved.", conflict.Name)
		if reason == "" {
			reason = taken
		} else {
			details = append(details, taken)
		}
		details = append(details, fmt.Sprintf("The record is at %q.", conflict.Path))
		if conflict.Skipped {
			details = append(details, `Choose another name or run "prompt-jail list" to see why the record was skipped.`)
		} else {
			details = append(details, `Choose another name or run "prompt-jail list" to check the record.`)
		}
		if conflict.LockErr != nil {
			// The record path above already locates the lock directory.
			details = append(details, sandbox.DiagnosticSentence(conflict.LockErr.Error()))
		}
	} else if both != nil {
		// An adapter error for an existing record includes its path below.
		// A new name without a record needs the directory lookup instead.
		if _, hasRecord := errors.AsType[*sandbox.AdapterError](both.Adapter); !hasRecord {
			err = withRecovery(err, r.Name)
		}
		details = append(details, sandbox.DiagnosticSentence(err.Error()))
	}
	return reason, details
}

func (r lifecycleResult) printPreview(cmd *cobra.Command, o *globalOptions, blocker error) error {
	if blocker != nil {
		r.BlockReason, r.BlockDetails = r.blocker(blocker)
		r.BlockReason = sandbox.DiagnosticSentence(r.BlockReason)
		r.BlockCodes, r.AdapterProblem = sandbox.PreviewBlockers(blocker)
	}
	return o.print(cmd.OutOrStdout(), r)
}

func (r lifecycleResult) blockedCreate(cause, blocker error) error {
	reason, details := r.blocker(blocker)
	lines := []string{sandbox.DiagnosticSentence(reason)}
	lines = append(lines, details...)
	lines = append(lines, sandbox.NoNewRecord+".")
	lines = append(lines, r.referenceAdvice()...)
	return &detailedError{
		cause:   cause,
		summary: fmt.Sprintf("could not create sandbox %q:", r.Name),
		details: lines,
	}
}

func (r lifecycleResult) unsyncedRemoval(err error) error {
	details := []string{
		sandbox.DiagnosticSentence(err.Error()),
		"The record no longer reserves this name.",
		stateLocationAdvice + ".",
		`Check the directory and run "prompt-jail list" before reusing the name.`,
	}
	if r.Action == deleteAction {
		details = append(details, "Do not retry deletion by name. It could target another sandbox.")
		if r.VolumeReference != "" {
			details = append(details, `Run "prompt-jail list --volume-references" to check the saved label values.`)
		}
	} else {
		details = append(details, r.referenceAdvice()...)
	}
	return &detailedError{
		cause:   err,
		summary: fmt.Sprintf("state directory sync failed during %s for sandbox %q:", r.Action, r.Name),
		details: details,
	}
}

func (r lifecycleResult) failure(err error) error {
	if recovery, ok := errors.AsType[*sandbox.RecoveryError](err); ok && recovery.Next == sandbox.CheckBeforeNameReuse {
		return r.unsyncedRemoval(err)
	}
	if r.Action == createAction {
		// Only failures before publication can promise that no new record exists.
		if blocker := sandbox.CreationBlocker(err); blocker != nil {
			return r.blockedCreate(err, blocker)
		}
		failure := sandbox.PunctuateError(withRecovery(err, r.Name))
		return &detailedError{cause: failure, summary: failure.Error(), details: r.referenceAdvice()}
	}
	action, name := r.Action, r.Name
	reason, details := r.blocker(err)
	if len(details) != 0 {
		return &detailedError{
			cause:   err,
			summary: fmt.Sprintf("could not %s sandbox %q:", action, name),
			details: append([]string{sandbox.DiagnosticSentence(reason)}, details...),
		}
	}
	return &detailedError{cause: err, summary: fmt.Sprintf("could not %s sandbox %q: %s", action, name, reason)}
}

// blocker keeps the same reason and recovery steps in previews and errors.
func (r lifecycleResult) blocker(err error) (string, []string) {
	reason, details := r.describeBlockers(err)
	if r.Action == createAction && sandbox.AdapterProblemOf(err) == sandbox.MissingAdapter {
		details = append(details, "To create the sandbox, use a build with an adapter for this backend.")
	}
	details = append(details, r.recordAdvice(err)...)
	if reason != "" {
		return reason, details
	}
	if len(details) != 0 {
		return sentence(err.Error()), details
	}
	var record sandbox.RecordError
	if errors.As(err, &record) {
		details := []string{fmt.Sprintf("The record is at %q.", record.Path)}
		if record.Kind == sandbox.RecordPermissionDenied {
			details = append(details, `After restoring access, run "prompt-jail list" to check the record before retrying.`)
		}
		reason := record.Message
		if record.Kind != sandbox.RecordUnsupportedVersion {
			reason = record.Label() + ": " + reason
		}
		return sandbox.DiagnosticSentence(reason), append(details, record.RepairSteps()...)
	}
	var missing sandbox.MissingRecord
	if errors.As(err, &missing) {
		reason := sentence(err.Error()) + ` Run "prompt-jail list" to see your records.`
		if r.Action == deleteAction {
			return reason, []string{`For label values saved by a previous deletion, run "prompt-jail list --volume-references".`}
		}
		return reason, nil
	}
	return sentence(withRecovery(err, r.Name).Error()), nil
}
