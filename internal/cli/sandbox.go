package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
	"github.com/grauzone-labs/prompt-jail/internal/sandbox"
	"github.com/grauzone-labs/prompt-jail/internal/terminal"
)

const statePathHelp = `

The state directory is prompt-jail/sandboxes under XDG_STATE_HOME (Unix)
or LOCALAPPDATA (Windows). For an unset or relative value, the base is
~/.local/state on Unix or AppData\Local under your home folder on Windows.
Relative paths trigger a warning on changes, previews and successful lists.`

const adapterHelp = "Without an adapter for the backend, only a dry run is available."

const changeHelp = `

Limits are 10 seconds for the lock and 10 minutes for the change.
A lock timeout leaves the sandbox untouched. If a change times out,
run "prompt-jail list" to check the outcome before retrying.
For state paths and identity checks, see "prompt-jail list --help".
A dry run exits 0 when it can print a plan, even if it reports a blocker.`

const cleanupHelp = `

After a failure, prompt-jail allows up to 30 seconds for cleanup, even
if you interrupted the command. Follow any recovery advice in the error.`

// sandboxCommands supplies the workstation and backend dependencies of the
// lifecycle commands. The released program has no adapters yet.
type sandboxCommands struct {
	stateDir func() (string, error)
	adapters sandbox.Adapters
}

func (s sandboxCommands) lifecycle() (sandbox.Lifecycle, error) {
	dir, err := s.stateDir()
	return sandbox.Lifecycle{Dir: dir, Adapters: s.adapters}, err
}

func (s sandboxCommands) changeLifecycle(cmd *cobra.Command) (sandbox.Lifecycle, error) {
	lifecycle, err := s.lifecycle()
	warnRelativeStateHome(cmd, lifecycle.Dir)
	return lifecycle, err
}

// Warn before a change or preview, and after a successful listing.
func warnRelativeStateHome(cmd *cobra.Command, dir string) {
	variable := sandbox.StateHomeVariable()
	if base := os.Getenv(variable); base != "" && !filepath.IsAbs(base) && dir != "" {
		warning := fmt.Sprintf("prompt-jail: ignoring relative %s. Using %q. Set %s to an absolute path.", variable, dir, variable)
		fmt.Fprintln(cmd.ErrOrStderr(), terminal.Line(warning))
	}
}

const identityAdvice = `  1. Do not delete the sandbox. Let any changes in progress finish.
  2. Check the backend, name and identifier against a trusted backup.
  3. Restore the record only if the backup confirms both labels. Otherwise ask
     the backend administrator to verify the sandbox and its volumes.
  4. Run "prompt-jail list" again. Confirm the identity before making changes.`

func (s sandboxCommands) newListCommand(o *globalOptions) *cobra.Command {
	var references bool
	cmd := readOnly(&cobra.Command{
		Use:   "list [options]",
		Short: "List sandboxes recorded on this workstation",
		Long: `List recorded sandboxes without starting them. If either container runs,
the status is "running". If both are stopped, it is "stopped".

JSON "status_reason" for unknown status can be "adapter_unavailable" or
"status_unverified". The first includes "adapter_problem" (missing,
unrecognized_backend or invalid_registration). The second has "status_detail".
Either can include "status_message" and a "busy" or "lock_error" detail.
Status checks take up to 5 seconds each and 15 seconds in total.

If the backend reports a different name or identifier, follow these steps.
` + identityAdvice + `

Use --volume-references for saved labels (JSON "volume_references").
Partial results include skipped files (JSON "record_errors") and exit 0.

Failures leave stdout empty and use plain text on stderr (exit 1).
  [no_readable_records]  Every record failed. See the skipped files.
  [store_unreadable]     Cannot locate or read the store.
  [store_unsafe]         A directory safety check failed.
  [list_cancelled]       Cancelled. Any partial results appear above.` + statePathHelp,
		Example: `  # List recorded sandboxes
  prompt-jail list

  # List recorded sandboxes as JSON
  prompt-jail list --output json

  # Read saved labels for deleted sandboxes, without contacting a backend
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
				result.RecordAdvice = listing.RecordAdvice
			}
			if err != nil && ctx.Err() == nil {
				return storeFailure(err, references)
			}
			for i := range result.RecordErrors {
				problem := &result.RecordErrors[i]
				problem.Message = sentence(problem.Message)
				if references && result.RecordAdvice == "" && problem.Kind == "damaged" {
					result.RecordAdvice = "Restore damaged references from a trusted copy. Check both labels on the backend before using them."
				}
			}
			hasRows := len(result.Sandboxes)+len(result.VolumeReferences) > 0
			cancelled := ctx.Err() != nil
			if !references && result.RecordAdvice != "" {
				target := `marked "Damaged record"`
				if hasRows && !cancelled && o.output == formatJSON {
					target = `with kind "damaged"`
				}
				result.RecordAdvice = "Apply these steps only to records " + target + ". For each affected sandbox, let any changes in progress finish first. " + result.RecordAdvice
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
	cmd.Flags().BoolVar(&references, "volume-references", false, "Read only saved labels for deleted sandboxes")
	return cmd
}

type volumeReference struct {
	sandbox.Record
	Path string `json:"path"`
}

type sandboxListResult struct {
	stateDir         string
	Sandboxes        []sandbox.Listed      `json:"sandboxes,omitzero"`
	VolumeReferences []volumeReference     `json:"volume_references,omitzero"`
	RecordErrors     []sandbox.RecordError `json:"record_errors,omitempty"`
	RecordAdvice     string                `json:"record_advice,omitempty"`
}

func storeFailure(err error, references bool) error {
	tag := "[store_unreadable]"
	if sandbox.IsUnsafeDirectory(err) {
		tag = "[store_unsafe]"
	}
	subject, _ := listSubject(references)
	return fmt.Errorf("%s could not list %s: %w", tag, subject, punctuateError(err))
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
	} else if len(r.Sandboxes) > 0 {
		fmt.Fprintln(table, "NAME\tIDENTIFIER\tBACKEND\tSTATUS")
	} else if len(r.RecordErrors) == 0 {
		return fmt.Sprintf("No sandboxes are recorded in %q.", r.stateDir)
	}
	var hints strings.Builder
	for _, listed := range r.Sandboxes {
		name := terminal.Line(string(listed.Name))
		status := listed.Status
		if status == sandbox.StatusUnknown {
			reason, advice := unknownStatusHint(listed, name)
			status += " (" + reason + ")"
			fmt.Fprintf(&hints, "%s: %s\n", name, advice)
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", name, terminal.Line(string(listed.ID)), terminal.Line(listed.Backend), status)
	}
	table.Flush()
	if hints.Len() > 0 {
		out.WriteByte('\n')
		out.WriteString(hints.String())
	}
	if len(r.RecordErrors) > 0 {
		if out.Len() > 0 {
			out.WriteByte('\n')
		}
		fmt.Fprintln(&out, skipped)
		for _, problem := range r.RecordErrors {
			fmt.Fprintln(&out, "  "+sentence(terminal.Line(problem.Error())))
		}
		if r.RecordAdvice != "" {
			fmt.Fprintln(&out, terminal.Line(r.RecordAdvice))
		}
	}
	return strings.TrimSuffix(out.String(), "\n")
}

func unknownStatusHint(listed sandbox.Listed, name string) (reason, advice string) {
	if listed.StatusDetail != "" {
		reason, advice = unverifiedStatusHint(listed, name)
	}
	var problem, step string
	switch listed.AdapterProblem {
	case sandbox.UnrecognizedBackend:
		problem, step = "unrecognized backend", unknownBackendAdvice+"\n  "+verifyWithAdministrator(listed.Record)
	case sandbox.InvalidRegistration:
		problem, step = "invalid adapter registration", "Use a corrected build of prompt-jail."
	case sandbox.MissingAdapter:
		problem, step = "adapter unavailable", labelLookup(listed.Record)
	default:
		return reason, advice
	}
	if reason == "" {
		return problem, step
	}
	return reason + ", " + problem, advice + "\n  " + step
}

func unverifiedStatusHint(listed sandbox.Listed, name string) (string, string) {
	switch listed.StatusDetail {
	case sandbox.DetailBusy:
		return "lock busy", `Wait for the other command to finish and run "prompt-jail list" again.`
	case sandbox.DetailLockError:
		return "lock check failed", terminal.Line(listed.StatusMessage) + " " + lockLocationAdvice + "."
	case sandbox.DetailNotFound:
		return "sandbox not found", fmt.Sprintf("If the sandbox is gone, run %q to clear its record. Confirm only if the identifier is still %q. Add --volumes only to remove its remaining volumes.", "prompt-jail delete "+name, terminal.Line(string(listed.ID)))
	case sandbox.DetailIdentityMismatch:
		return "identity mismatch", "Check the identity before making changes.\n" + identityAdvice
	case sandbox.DetailCheckTimeout:
		return "check timed out", `Check that the backend is responding, then run "prompt-jail list" again.`
	case sandbox.DetailCheckSkipped:
		return "check skipped", terminal.Line(listed.StatusMessage) + ` Run "prompt-jail list" again.`
	default:
		message := sentence(terminal.Line(listed.StatusMessage))
		if listed.StatusMessage == sandbox.NoPublicDiagnostic {
			message += fmt.Sprintf(" Check the %s service and your permissions, then look up identifier %s in the backend logs.", terminal.Line(listed.Backend), terminal.Line(string(listed.ID)))
		}
		return "backend error", "Backend report: " + message + ` After checking backend access, run "prompt-jail list" again.`
	}
}

// A public diagnostic may already end with punctuation.
func sentence(message string) string {
	if endsSentence(message) {
		return message
	}
	return message + "."
}

func endsSentence(message string) bool {
	return strings.HasSuffix(message, ".") || strings.HasSuffix(message, "!") || strings.HasSuffix(message, "?")
}

func punctuateError(err error) error {
	if endsSentence(err.Error()) {
		return err
	}
	return fmt.Errorf("%w.", err)
}

func (r lifecycleResult) failure(err error) error {
	action, name := r.Action, r.Name
	reason, details := r.blocker(err)
	if len(details) != 0 {
		return &detailedError{
			cause:   err,
			summary: fmt.Sprintf("could not %s sandbox %q:", action, name),
			details: append([]string{reason}, details...),
		}
	}
	return &detailedError{cause: err, summary: fmt.Sprintf("could not %s sandbox %q: %s", action, name, reason)}
}

func (s sandboxCommands) newCreateCommand(o *globalOptions, backends []backendRegistration) *cobra.Command {
	var backendName string
	cmd := showsDryRun(&cobra.Command{
		Use:   "create <name> [options]",
		Short: "Create a stopped sandbox",
		Long: adapterHelp + `

Create a stopped sandbox and record it on this workstation. Choose a backend
with --backend. Run "prompt-jail backend list" to see the known backends.

A name uses 1 to 40 lowercase letters, digits or hyphens, and cannot start
or end with a hyphen. The sandbox gets a separate identifier for the backend.

The start command checks the sandbox's network before running it.` + cleanupHelp + changeHelp,
		Example: `  # Preview creating a sandbox
  prompt-jail create demo --backend podman --dry-run

  # Create a sandbox when an adapter for backend "podman" is available
  prompt-jail create demo --backend podman`,
		Args: func(cmd *cobra.Command, args []string) error {
			if strings.HasPrefix(backendName, "-") {
				return newUsageError(cmd, "option --backend needs a backend name, got %q", backendName)
			}
			if err := sandboxNameArgument(cmd, args); err != nil {
				return err
			}
			if backendName == "" {
				return newUsageError(cmd, "create requires --backend <backend>. %s.", backendNamesHint)
			}
			_, err := namedBackend(cmd, backends, backendName)
			return err
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			result := lifecycleResult{Action: "create", DryRun: o.dryRun, Record: sandbox.Record{Name: backend.SandboxName(args[0]), Backend: backendName}}
			lifecycle, err := s.changeLifecycle(cmd)
			if o.dryRun {
				if err == nil {
					err = lifecycle.PreviewCreate(result.Name, backendName)
				}
				return result.printPreview(cmd, o, err)
			}
			if err != nil {
				return result.failure(err)
			}
			ctx, cancel := lifecycleSignalContext(cmd.Context())
			defer cancel()
			record, err := lifecycle.Create(ctx, result.Name, backendName)
			if err != nil {
				if reason, details := result.describeBlockers(err); len(details) != 0 {
					return &detailedError{
						cause:   err,
						summary: fmt.Sprintf("could not create sandbox %q: %s", result.Name, reason),
						details: append(details, "No new record was created."),
					}
				}
				return punctuateError(withRecovery(err, result.Name))
			}
			result.Record = record
			return o.print(cmd.OutOrStdout(), result)
		},
	})
	cmd.Flags().StringVar(&backendName, "backend", "", "Create on this `backend` (required)")
	return cmd
}

func sandboxNameArgument(cmd *cobra.Command, args []string) error {
	switch {
	case len(args) == 0:
		return newUsageError(cmd, "specify a sandbox name")
	case len(args) > 1:
		return newUsageError(cmd, "unexpected argument %q", args[1])
	}
	if err := backend.SandboxName(args[0]).Validate(); err != nil {
		return newUsageError(cmd, "%v", err)
	}
	return nil
}

type lifecycleResult struct {
	Action string `json:"action"`
	DryRun bool   `json:"dry_run"`
	sandbox.Record
	blockOnOwnLine         bool
	SandboxDeleted         *bool    `json:"sandbox_deleted,omitempty"`
	RetainedVolumesRemoved bool     `json:"retained_volumes_removed,omitempty"`
	BlockReason            string   `json:"block_reason,omitempty"`
	RemoveVolumes          *bool    `json:"remove_volumes,omitempty"`
	VolumeReference        string   `json:"volume_reference,omitempty"`
	BlockDetails           []string `json:"block_details,omitempty"`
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
		var plannedVolumes string
		if r.RemoveVolumes != nil {
			plannedVolumes = " and keep its volumes"
			if *r.RemoveVolumes {
				plannedVolumes = " and remove its volumes"
			}
		}
		preview := fmt.Sprintf("Dry run: plan to %s sandbox %s%s.", r.Action, target, plannedVolumes)
		if r.BlockReason != "" {
			separator := " "
			if r.blockOnOwnLine {
				separator = "\n  "
			}
			preview += "\nCannot run now:" + separator + terminal.Line(r.BlockReason)
			for _, line := range r.BlockDetails {
				preview += "\n  " + terminal.Line(line)
			}
		}
		return preview
	}
	if r.Action == "create" {
		start := "prompt-jail start " + terminal.Line(string(r.Name))
		return fmt.Sprintf("Created stopped sandbox %s. Run %q to start it.", target, start)
	}
	if r.Action == "delete" {
		deleted := r.SandboxDeleted != nil && *r.SandboxDeleted
		outcome := "Removed the record for sandbox " + target + "."
		if deleted {
			outcome = "Deleted sandbox " + target + " and removed its record."
		}
		if r.VolumeReference != "" {
			return fmt.Sprintf("%s Any volumes remain on the backend.\nSaved the volume labels in %q.", outcome, r.VolumeReference)
		}
		if r.RetainedVolumesRemoved {
			return outcome + " Removed the retained volumes."
		}
		if deleted {
			return outcome + " Removed any volumes it had."
		}
		return outcome + " The sandbox and its volumes are absent from the backend."
	}
	status := map[string]string{"start": sandbox.StatusRunning, "stop": sandbox.StatusStopped}[r.Action]
	return fmt.Sprintf("Sandbox %s is %s.", target, status)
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
		taken := fmt.Sprintf("sandbox name %q is already reserved.", conflict.Name)
		if reason == "" {
			reason = taken
		} else {
			details = append(details, "Another blocker: "+taken)
		}
		details = append(details, fmt.Sprintf("The record is at %q.", conflict.Path))
		if conflict.Skipped {
			details = append(details, `Choose another name or run "prompt-jail list" to see why the record was skipped.`)
		} else {
			details = append(details, `Choose another name or run "prompt-jail list" to check the record.`)
		}
	} else if both != nil {
		details = append(details, "Another blocker: "+sentence(withRecovery(err, r.Name).Error()))
	}
	return reason, details
}

func (r lifecycleResult) printPreview(cmd *cobra.Command, o *globalOptions, blocker error) error {
	if blocker != nil {
		r.BlockReason, r.BlockDetails = r.blocker(blocker)
		var problem sandbox.RecordError
		r.blockOnOwnLine = errors.As(blocker, &problem)
	}
	return o.print(cmd.OutOrStdout(), r)
}

func (s sandboxCommands) previewTarget(cmd *cobra.Command, o *globalOptions, result lifecycleResult) error {
	lifecycle, err := s.changeLifecycle(cmd)
	if err != nil {
		return result.printPreview(cmd, o, err)
	}
	var record sandbox.Record
	if result.RemoveVolumes != nil {
		record, err = lifecycle.DeleteTarget(result.Name, backend.DeleteOptions{RemoveVolumes: *result.RemoveVolumes})
	} else {
		record, err = lifecycle.Target(result.Name)
	}
	if record.Name != "" {
		result.Record = record
	}
	return result.printPreview(cmd, o, err)
}

func (s sandboxCommands) newStartCommand(o *globalOptions) *cobra.Command {
	return s.newStartStopCommand(o, "start", "Start a sandbox",
		`Start a sandbox by its recorded name. Before and after starting, prompt-jail
checks the sandbox's network and verifies that the backend reports the
recorded name and identifier.

The agent container must connect only to its gateway, which is the only
container with an outside network connection. A stopped sandbox with a bad
network stays stopped. If startup fails, a running sandbox fails a network
check, or the identity check after startup fails, prompt-jail rechecks
the identity before trying to stop the sandbox.
If the new check cannot confirm the identity, prompt-jail warns that the
sandbox may still be running and avoids stopping a possible replacement.`+cleanupHelp,
		sandbox.Lifecycle.Start)
}

// lifecycleSignalContext lets a lifecycle operation handle interruption.
func lifecycleSignalContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
}

func (s sandboxCommands) newStopCommand(o *globalOptions) *cobra.Command {
	return s.newStartStopCommand(o, "stop", "Stop a sandbox",
		`Stop a sandbox by its recorded name. prompt-jail checks that the backend
reports the recorded name and identifier before stopping it. It checks
again that the same sandbox has stopped before reporting success. This
final check has its own 5 seconds, even if you interrupt the command.
The record and volumes stay in place.`, sandbox.Lifecycle.Stop)
}

// newStartStopCommand passes the configured lifecycle as the receiver of the
// operation, a Lifecycle method supplied by the start or stop constructor.
func (s sandboxCommands) newStartStopCommand(o *globalOptions, action, short, long string,
	operation func(sandbox.Lifecycle, context.Context, backend.SandboxName) (sandbox.Record, error),
) *cobra.Command {
	return showsDryRun(&cobra.Command{
		Use:   action + " <name> [options]",
		Short: short,
		Long:  adapterHelp + "\n\n" + long + changeHelp,
		Example: fmt.Sprintf(`  # %s
  prompt-jail %s demo

  # Preview the %s command
  prompt-jail %s demo --dry-run`, short, action, action, action),
		Args: sandboxNameArgument,
		RunE: func(cmd *cobra.Command, args []string) error {
			result := lifecycleResult{Action: action, DryRun: o.dryRun, Record: sandbox.Record{Name: backend.SandboxName(args[0])}}
			if o.dryRun {
				return s.previewTarget(cmd, o, result)
			}
			lifecycle, err := s.changeLifecycle(cmd)
			if err != nil {
				return result.failure(err)
			}
			ctx, cancel := lifecycleSignalContext(cmd.Context())
			defer cancel()
			record, err := operation(lifecycle, ctx, result.Name)
			if err != nil {
				return result.failure(err)
			}
			result.Record = record
			return o.print(cmd.OutOrStdout(), result)
		},
	})
}

// blocker keeps the same reason and recovery steps in previews and errors.
func (r lifecycleResult) blocker(err error) (string, []string) {
	var problem *sandbox.AdapterError
	if reason, details := r.describeBlockers(err); reason != "" {
		if errors.As(err, &problem) {
			details = append(details, r.adapterAdvice(problem, true)...)
		}
		return reason, details
	}
	var record sandbox.RecordError
	if errors.As(err, &record) {
		details := []string{fmt.Sprintf("The record is at %q.", record.Path)}
		return record.Label() + ": " + sentence(record.Message), append(details, record.RepairSteps()...)
	}
	var missing sandbox.MissingRecord
	if errors.As(err, &missing) {
		reason := sentence(err.Error()) + ` Run "prompt-jail list" to see your records.`
		if r.Action == "delete" {
			return reason, []string{`For labels saved by a previous deletion, run "prompt-jail list --volume-references".`}
		}
		return reason, nil
	}
	if errors.As(err, &problem) {
		return sentence(err.Error()), r.adapterAdvice(problem, false)
	}
	return sentence(withRecovery(err, r.Name).Error()), nil
}

func labelLookup(record sandbox.Record) string {
	return terminal.Line(fmt.Sprintf("Look up identifier %q on backend %q and verify the sandbox name label %q. Ask the backend administrator if you need the label keys.", record.ID, record.Backend, record.Name))
}

func verifyWithAdministrator(record sandbox.Record) string {
	return terminal.Line(fmt.Sprintf("Ask the backend administrator to verify identifier %q and name %q.", record.ID, record.Name))
}

func adapterLookup(problem *sandbox.AdapterError) []string {
	record := problem.Record
	advice := []string{fmt.Sprintf("The record is at %q.", problem.Path)}
	if problem.UnknownBackend {
		advice = append(advice, unknownBackendAdvice, verifyWithAdministrator(record))
	} else {
		advice = append(advice, labelLookup(record))
	}
	return advice
}

const manualRecovery = "Manual recovery is an alternative to retrying."

// Keep each recovery step together in JSON and wrap it over two lines in help.
func archiveSteps(separator string) []string {
	return []string{
		"If you cannot verify the identity, leave the sandbox record in place." + separator +
			"Save the identifier, name and backend if you can read them.",
		"Wait for changes to finish and verify that the sandbox is gone." + separator +
			"Only then move the record outside the state directory.",
		"This keeps any volumes but creates no volume reference." + separator +
			"You cannot target those volumes with --volumes afterward.",
	}
}

func (r lifecycleResult) adapterAdvice(problem *sandbox.AdapterError, blocked bool) []string {
	advice := adapterLookup(problem)
	if r.Action != "delete" {
		if problem.UnknownBackend {
			return append(advice, "Keep the record in place until you have verified the backend and both labels.")
		}
		advice = append(advice, "Keep the record. Retry once an adapter is available and both labels match.")
		return advice
	}
	if problem.UnknownBackend {
		if *r.RemoveVolumes {
			return append(advice, "Keep the record in place. Verify the backend and both labels before attempting to remove volumes.")
		}
	} else {
		remove := "prompt-jail delete " + string(problem.Record.Name) + " --volumes"
		retry := fmt.Sprintf("%q once an adapter is available and both labels match.", remove)
		if *r.RemoveVolumes {
			return append(advice, "Keep the record. This build cannot remove the volumes.", "Retry "+retry)
		}
		advice = append(advice, "Keep the record for a later retry. To remove volumes too, use "+retry)
	}
	if blocked {
		// Avoid suggesting manual edits while the lock or reference check fails.
		return append(advice, `Leave the sandbox record in place. After resolving the other blocker, see "prompt-jail delete --help" for manual recovery.`)
	}
	steps := archiveSteps(" ")
	steps[0] = manualRecovery + " " + steps[0]
	return append(advice, steps...)
}

func (s sandboxCommands) newDeleteCommand(o *globalOptions) *cobra.Command {
	var removeVolumes bool
	cmd := showsDryRun(&cobra.Command{
		Use:   "delete <name> [options]",
		Short: "Delete a sandbox after confirmation",
		Long: adapterHelp + `

A busy lock or conflicting volume reference stops delete before the prompt.
Confirm with y or yes (any case). Other answers or end of input cancel
with exit 1. A dry run checks for blockers and skips the prompt.

Delete keeps volumes by default. See "prompt-jail list --volume-references"
for saved labels. Use --volumes to remove volumes too. Shared folders stay
in place. If nothing remains on the backend, delete only clears the record.
JSON gives the outcome in "sandbox_deleted" and the path to any saved
labels in "volume_reference". If the command removed only retained
volumes, "retained_volumes_removed" is true.

If the adapter is missing, keep the record. Retry when an adapter can verify
the name and identifier. Ask the backend administrator for label keys.

` + manualRecovery + `
` + strings.Join(archiveSteps("\n"), "\n") + changeHelp,
		Example: `  # Delete a sandbox and keep its volumes
  prompt-jail delete demo

  # Preview deleting a sandbox and its volumes
  prompt-jail delete demo --volumes --dry-run`,
		Args: sandboxNameArgument,
		RunE: func(cmd *cobra.Command, args []string) error {
			result := lifecycleResult{Action: "delete", DryRun: o.dryRun, Record: sandbox.Record{Name: backend.SandboxName(args[0])}, RemoveVolumes: &removeVolumes}
			if o.dryRun {
				return s.previewTarget(cmd, o, result)
			}
			lifecycle, err := s.changeLifecycle(cmd)
			if err != nil {
				return result.failure(err)
			}
			options := backend.DeleteOptions{RemoveVolumes: removeVolumes}
			record, err := lifecycle.DeleteTarget(result.Name, options)
			if err != nil {
				return result.failure(err)
			}
			if err := confirmDelete(cmd, record, removeVolumes); err != nil {
				return punctuateError(err)
			}
			ctx, cancel := lifecycleSignalContext(cmd.Context())
			defer cancel()
			deletion, err := lifecycle.Delete(ctx, record, options)
			if err != nil {
				return result.failure(err)
			}
			result.Record = record
			result.SandboxDeleted = &deletion.SandboxDeleted
			result.RetainedVolumesRemoved = deletion.RetainedVolumesRemoved
			result.VolumeReference = deletion.VolumeReference
			return o.print(cmd.OutOrStdout(), result)
		},
	})
	cmd.Flags().BoolVar(&removeVolumes, "volumes", false, "Remove the sandbox's volumes as well")
	return cmd
}

func confirmDelete(cmd *cobra.Command, record sandbox.Record, removeVolumes bool) error {
	volumeAction := "Volumes will stay on the backend. To remove them too, answer no and retry with --volumes."
	if removeVolumes {
		volumeAction = "This sandbox's volumes, if any, will also be removed."
	}
	if _, err := fmt.Fprintf(cmd.ErrOrStderr(), "%s\nDelete sandbox %s (identifier %s) on backend %s? [y/N] ",
		volumeAction, terminal.Line(string(record.Name)), terminal.Line(string(record.ID)), terminal.Line(record.Backend)); err != nil {
		return fmt.Errorf("write the delete prompt: %w", err)
	}
	answer := bufio.NewScanner(cmd.InOrStdin())
	answer.Scan()
	choice := strings.TrimSpace(answer.Text())
	yes := strings.EqualFold(choice, "y") || strings.EqualFold(choice, "yes")
	// End the prompt line even when input is piped and has no terminal echo.
	if _, err := fmt.Fprintln(cmd.ErrOrStderr()); err != nil {
		return fmt.Errorf("write after the delete prompt: %w", err)
	}
	if err := answer.Err(); err != nil {
		return fmt.Errorf("read confirmation: %w", err)
	}
	if !yes {
		return errors.New("deletion cancelled. Answer y or yes on standard input to confirm")
	}
	return nil
}
