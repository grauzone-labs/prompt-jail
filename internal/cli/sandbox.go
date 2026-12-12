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
	"time"

	"github.com/spf13/cobra"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
	"github.com/grauzone-labs/prompt-jail/internal/sandbox"
	"github.com/grauzone-labs/prompt-jail/internal/terminal"
)

const adapterHelp = "Without an adapter for the backend, only a dry run is available."

var changeHelp = fmt.Sprintf(`

With an adapter, a lock timeout (%d seconds) means no backend change.
If a change times out (%d minutes), run "prompt-jail list" before retrying.
For codes, state paths and identity checks, see "prompt-jail list --help".
A dry run exits 0 when it can print a plan, even if it reports a blocker.
JSON blockers use "block_codes", "block_reason" and any "adapter_problem".`, sandbox.LockTimeout/time.Second, sandbox.ChangeTimeout/time.Minute)

var cleanupHelp = fmt.Sprintf(`

After a failure, prompt-jail allows up to %d seconds for cleanup, even
if you interrupted the command. Pressing Ctrl-C again does not skip cleanup.`, sandbox.CleanupTimeout/time.Second)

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

// A public diagnostic may already end with punctuation.
func sentence(message string) string {
	if sandbox.EndsSentence(message) {
		return message
	}
	return message + "."
}

const referenceListHelp = `Run "prompt-jail list --volume-references" for details.`

func (s sandboxCommands) newCreateCommand(o *globalOptions, backends []backendRegistration) *cobra.Command {
	var backendName string
	cmd := showsDryRun(&cobra.Command{
		Use:   "create <name> [options]",
		Short: "Create a stopped sandbox",
		Long: `Create a stopped sandbox and record it on this workstation.
` + adapterHelp + `

Choose a backend with --backend. Run "prompt-jail backend list" to see
the known backends.

A name uses 1 to 40 lowercase letters, digits or hyphens, and cannot start
or end with a hyphen. The sandbox gets a separate identifier for the backend.

A dry run checks whether the name is reserved or its lock is busy.
Both previews and real attempts report any volume references found for
this name, including unreadable ones. References do not reserve the name.
` + referenceListHelp + `
For matching files, JSON includes this advice in "volume_reference_advice".` + cleanupHelp + changeHelp,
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
			result := lifecycleResult{Action: createAction, DryRun: o.dryRun, Record: sandbox.Record{Name: backend.SandboxName(args[0]), Backend: backendName}}
			lifecycle, err := s.changeLifecycle(cmd)
			if o.dryRun {
				if err == nil {
					err = lifecycle.PreviewCreate(result.Name, backendName)
					result.setReferenceHints(lifecycle.VolumeReferenceHints(cmd.Context(), result.Name))
				}
				return result.printPreview(cmd, o, err)
			}
			if err != nil {
				return result.blockedCreate(err, err)
			}
			ctx, cancel := lifecycleSignalContext(cmd.Context())
			record, err := lifecycle.Create(ctx, result.Name, backendName)
			cancel()
			// A signal can interrupt creation. The local lookup still uses the
			// caller's context so it can report references from earlier deletions.
			result.setReferenceHints(lifecycle.VolumeReferenceHints(cmd.Context(), result.Name))
			if err != nil {
				return result.failure(err)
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

func (s sandboxCommands) previewTarget(cmd *cobra.Command, o *globalOptions, result lifecycleResult) error {
	lifecycle, err := s.changeLifecycle(cmd)
	if err != nil {
		return result.printPreview(cmd, o, err)
	}
	var record sandbox.Record
	if options, ok := result.deleteOptions(); ok {
		record, err = lifecycle.DeleteTarget(result.Name, options)
	} else {
		record, err = lifecycle.Target(result.Name)
	}
	if record.Name != "" {
		result.Record = record
	}
	return result.printPreview(cmd, o, err)
}

func (s sandboxCommands) newStartCommand(o *globalOptions) *cobra.Command {
	return s.newStartStopCommand(o, &cobra.Command{
		Use:   "start <name> [options]",
		Short: "Start a sandbox",
		Long: fmt.Sprintf(`Start a sandbox by its recorded name.
`+adapterHelp+`

Before and after starting, prompt-jail checks the sandbox's network and
verifies that the backend reports the recorded name and identifier.
Each status check has up to %d seconds within the change limit.

The agent container must connect only to its gateway, which is the only
container with an outside network connection. A stopped sandbox with a bad
network stays stopped. If startup fails, a running sandbox fails a network
check, or the identity check after startup fails, prompt-jail rechecks
the identity before trying to stop the sandbox.
If the new check cannot confirm the identity, prompt-jail warns that the
sandbox may still be running and avoids stopping a possible replacement.`, sandbox.StatusTimeout/time.Second) + cleanupHelp,
	}, sandbox.StatusRunning, sandbox.Lifecycle.Start)
}

// lifecycleSignalContext lets a lifecycle operation handle interruption.
func lifecycleSignalContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
}

func (s sandboxCommands) newStopCommand(o *globalOptions) *cobra.Command {
	return s.newStartStopCommand(o, &cobra.Command{
		Use:   "stop <name> [options]",
		Short: "Stop a sandbox",
		Long: fmt.Sprintf(`Stop a sandbox by its recorded name.
`+adapterHelp+`

Before stopping the sandbox, prompt-jail checks its name and identifier.
This check has up to %[1]d seconds within the change limit.
After a stop attempt, prompt-jail checks whether the same sandbox stopped,
even on failure, unless the backend reports a missing or mismatched sandbox.
This final check has its own %[1]d seconds, even if you interrupt the command.
The record and volumes stay in place.`, sandbox.StatusTimeout/time.Second),
	}, sandbox.StatusStopped, sandbox.Lifecycle.Stop)
}

// newStartStopCommand passes the configured lifecycle as the receiver of the
// operation, a Lifecycle method supplied by the start or stop constructor.
func (s sandboxCommands) newStartStopCommand(o *globalOptions, command *cobra.Command, status string,
	operation func(sandbox.Lifecycle, context.Context, backend.SandboxName) (sandbox.Record, error),
) *cobra.Command {
	action := command.Name()
	command.Long += fmt.Sprintf(`

On success, JSON reports the verified "status" as %q.
A dry run omits "status".`, status) + changeHelp
	command.Example = fmt.Sprintf(`  # %s
  prompt-jail %s demo

  # Preview the %s command
  prompt-jail %s demo --dry-run`, command.Short, action, action, action)
	command.Args = sandboxNameArgument
	command.RunE = func(cmd *cobra.Command, args []string) error {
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
		result.Status = status
		return o.print(cmd.OutOrStdout(), result)
	}
	return showsDryRun(command)
}

func (s sandboxCommands) newDeleteCommand(o *globalOptions) *cobra.Command {
	var removeVolumes bool
	cmd := showsDryRun(&cobra.Command{
		Use:   "delete <name> [options]",
		Short: "Delete a sandbox after confirmation",
		Long: `Delete the sandbox on its backend and free its name on this workstation.
` + adapterHelp + `

Before prompting, delete checks for a usable adapter and a free lock.
When keeping volumes, it also checks for a conflicting volume reference.
Confirm with y or yes (any case). Other replies or no input cancel (exit 1).
Only after confirmation does delete wait up to ` + fmt.Sprintf("%d", sandbox.LockTimeout/time.Second) + ` seconds for the lock.

By default, delete keeps volumes and saves their label values locally.
If nothing remains on the backend, delete only clears the record.
JSON reports "sandbox_deleted" and any saved "volume_reference" path.
If only retained volumes were removed, "retained_volumes_removed" is true.

If you plan to retry, keep the record until an adapter verifies both labels.
Manual recovery requires a verified sandbox identity.
If you cannot verify it, leave the sandbox record in place.
  1. Wait for changes to finish. Save the name, identifier and backend if known.
  2. Match the backend's name and identifier labels to the record.
     Check retained volumes or ask the backend administrator for help.
  3. Verify that the sandbox is gone.
  4. Only then move the record outside the state directory.
` + manualVolumeWarning + ` Any volumes remain on the backend.
You cannot target those volumes with --volumes afterward.` + changeHelp,
		Example: `  # Delete a sandbox and keep its volumes
  prompt-jail delete demo

  # Preview deleting a sandbox and its volumes without a prompt
  prompt-jail delete demo --volumes --dry-run

  # Look up label values saved by earlier deletions
  prompt-jail list --volume-references`,
		Args: sandboxNameArgument,
		RunE: func(cmd *cobra.Command, args []string) error {
			result := lifecycleResult{Action: deleteAction, DryRun: o.dryRun, Record: sandbox.Record{Name: backend.SandboxName(args[0])}, RemoveVolumes: &removeVolumes}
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
				return sandbox.PunctuateError(err)
			}
			ctx, cancel := lifecycleSignalContext(cmd.Context())
			defer cancel()
			deletion, err := lifecycle.Delete(ctx, record, options)
			result.VolumeReference = deletion.VolumeReference
			if err != nil {
				return result.failure(err)
			}
			result.Record = record
			result.SandboxDeleted = &deletion.SandboxDeleted
			result.RetainedVolumesRemoved = deletion.RetainedVolumesRemoved
			return o.print(cmd.OutOrStdout(), result)
		},
	})
	cmd.Flags().BoolVar(&removeVolumes, "volumes", false, "Remove sandbox volumes too. Shared folders stay in place.")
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
