# Sandbox lifecycle

Run `prompt-jail list` to see saved sandboxes or `prompt-jail delete demo --dry-run` to preview a change. An adapter connects prompt-jail to the backend that runs your sandboxes. This build has no adapters yet, so it can list records and preview changes only.

- [Read a listing](#listing-sandboxes) or [troubleshoot a failed listing](#failed-listings)
- [Find the state directory](#state-directory-and-recovery) or [recover a record](#recovering-a-sandbox-record)
- [Preview changes](#previewing-changes), [check time limits](#time-limits) or [find retained volumes](#deleting-a-sandbox-and-finding-retained-volumes)

## Listing sandboxes

`prompt-jail list` reads the [state store](../CONTEXT.md#configuration-and-state) without starting anything. Each sandbox has an agent container for the coding agent and a gateway container for outside network access.

| Status | Meaning |
| --- | --- |
| `running` | At least one container runs. |
| `stopped` | Both containers are stopped. |
| `unknown` | The adapter is unavailable or prompt-jail could not verify status. |

`prompt-jail list --output json` returns a `sandboxes` array. Each row has `name`, `id`, `backend` and `status`. An empty state directory gives `{"sandboxes":[]}`. In text mode, an empty listing shows the directory checked.

**Missing a restored sandbox?** Record files use `sandbox-<name>.json`, for example `sandbox-demo.json`. Files ending in `.backup` are ignored. An empty text listing explains this if it finds `sandbox-*.json.backup`. If the record already exists, [check it](#recovering-a-sandbox-record) before restoring a backup.

### Unknown status

Text shows the cause beside each name. It explains repeated missing-adapter and lock problems once. JSON gives each row its own explanation. Read `status_reason` first. Run `prompt-jail list --help` for the offline code reference.

- `adapter_unavailable` means this build cannot use the backend. See `adapter_problem` and `adapter_message`.
- `status_unverified` means an adapter is available but a check failed or was skipped. See `status_detail` and any `status_message`.

In this example, a test adapter for `podman` could not find `alpha`. No adapter was available for `proxmox`, so prompt-jail could not check `beta`. The excerpt shows selected fields from `prompt-jail list --output json`.

```json
{
  "sandboxes": [
    {"name":"alpha","status":"unknown","status_reason":"status_unverified","status_detail":"not_found"},
    {"name":"beta","status":"unknown","status_reason":"adapter_unavailable","adapter_problem":"missing"}
  ]
}
```

If the row is `busy`, the identifier may be out of date. Wait for the other command to finish, then run `prompt-jail list` again. Use the refreshed row for the checks below.

| `adapter_problem` | Next step |
| --- | --- |
| `missing` | Look up the current identifier on the recorded backend and verify that the name label matches the `NAME` column (`name` in JSON). If needed, ask the backend administrator for the label keys. |
| `unrecognized_backend` | Run `prompt-jail backend list`. Compare the record with a trusted backup. Identify the backend that created the sandbox and ask its administrator to verify the name and identifier labels. |
| `invalid_registration` | Use a corrected build of prompt-jail. |

A lock problem can accompany either reason. For example, `"status_reason":"adapter_unavailable"`, `"adapter_problem":"missing"` and `"status_detail":"busy"` describe a missing adapter and a busy lock. The two messages explain each separately. With a missing adapter and a successful lock check, `status_detail` is absent.

| `status_detail` | Next step |
| --- | --- |
| `busy` | The identifier may be out of date. Wait for the [other command](#if-a-sandbox-is-busy) to finish, then run `prompt-jail list` again before using it. |
| `lock_error` | Read `status_message`. Check the [file type, owner, permissions and hard links](#state-directory-and-recovery) of `.lock`. |
| `not_found` | Verify the sandbox is gone before running `prompt-jail delete <name>` to clear the record. Confirm only if the identifier matches the listing. |
| `identity_mismatch` | Do not delete the sandbox. Follow the [identity checks](#recovering-a-sandbox-record). |
| `backend_error` | Read the public diagnostic. If unavailable, check backend access and permissions, then look up the identifier in the backend logs. |
| `check_timeout` | A check timed out. Check backend access and retry. |
| `check_skipped` | In a successful listing, the [deadline](#time-limits) expired before the check began. Run `prompt-jail list` again. |

### Skipped records

**A partial listing exits 0.** Scripts should check `record_errors` even after a successful exit. Text shows skipped files and paths after the table on stdout. In JSON, `record_errors` lists each `path`, `kind` and `message`. The report omits empty `record_errors` and `record_advice` fields.

Unreadable records still reserve names. Check skipped files if `create` reports a conflict.

For example, another command might delete `demo` between the initial scan and the second read. If `list` finds the record gone, it omits the row. If it also fails to release the lock, a partial JSON listing includes an entry in `record_errors` with `"kind":"changed"`. Its `message` explains both the missing record and the lock failure.

| `kind` | Text label | Next step |
| --- | --- | --- |
| `damaged` | Damaged record | Follow `record_advice` or the [recovery steps](#recovering-a-sandbox-record). |
| `permission_denied` | Cannot read record | Check that you can read the file and enter each parent directory. |
| `unsupported_version` | Unsupported version | Keep the record in place. Do not edit the schema version. Try a newer build. |
| `unsafe_file` | Unsafe file | Check [file safety](#state-directory-and-recovery). Leave the path unchanged if you cannot verify it. |
| `changed` | Record changed | Wait for changes to finish and list again. |
| `read_error` | Read error | Check the file and storage device. |

### Failed listings

**Check the exit code before parsing JSON.** On failure, `list` exits 1 with empty stdout. Even with `--output json`, stderr contains plain text. Any findings precede the final `prompt-jail:` line. Only `list` uses the bracketed error tags below. A dry run can report `store_unreadable` or `store_unsafe` without brackets in `block_codes`.

| Error tag | Meaning |
| --- | --- |
| `[no_readable_records]` | Every record or every requested volume reference failed to load. Follow the advice above the error. |
| `[store_unreadable]` | Check the state directory path, permissions and parent directories. |
| `[store_unsafe]` | A directory failed a safety check. Follow the error's instructions. |
| `[list_cancelled]` | The listing was interrupted, for example by Ctrl-C. On Unix, `SIGTERM` and `SIGHUP` also cancel it. The report on stderr keeps completed rows and adapter problems, and marks unfinished checks as skipped. |

## State directory and recovery

Run `prompt-jail list --help` to see the resolved directory below the options. Help never opens or creates it.

| System | State directory | Default base |
| --- | --- | --- |
| Unix, including macOS | `$XDG_STATE_HOME/prompt-jail/sandboxes` | `~/.local/state` |
| Windows | `%LOCALAPPDATA%\prompt-jail\sandboxes` | `AppData\Local` under your home folder |

Use absolute paths. Unset or relative values select the default. For relative values, stderr shows the path in use before a change or preview and after a successful listing.

Your account must own the directory and files. Protect both against other users writing to them. Records, volume references and `.lock` must be regular files with one hard link each. For records and volume references, prompt-jail does not follow symbolic links.

- **Records and references.** Verify against a trusted backup before changing permissions. If you have no backup, leave the file in place. Verify ownership, permissions and hard links yourself or ask your local system administrator.
- **Lock file.** Leave `.lock` in place. It needs no backup. On Unix, after checking ownership, file type and link count, run `chmod go-w -- .lock` in the state directory to remove group and other write access.
- **Unix.** In the state directory, run `ls -ld .lock` or replace `.lock` with the record or reference filename. The first three fields show the file type and permissions, link count and owner. Look for a regular file (a leading `-`), a link count of `1` and your own account. Remove group and other write access to the directory and files. Use parent directories owned by you or root. A shared writable parent needs the sticky bit or a private ancestor.
- **Windows.** Check the owner and permissions in the file's security settings. Avoid junctions and reparse points. Parents must belong to you, administrators, the system or TrustedInstaller. Limit write access to you, administrators and the system. Unfamiliar access rules or grants allowing others to write or replace files block access, even with a separate denial.

**Linux directory sync failures.** If prompt-jail removed a record but could not sync the state directory, that record no longer reserves the name. The removal or a newly saved volume reference may not survive a crash. Check the state directory and run `prompt-jail list` before reusing the name. If deletion saved a reference, check `prompt-jail list --volume-references` too. Retrying deletion by name could target a different sandbox.

**Windows crash recovery.** prompt-jail syncs the record file but does not sync the state directory. A newly saved record or volume reference may be missing after a crash, or a removed record may reappear. Check the backend before retrying a change or reusing a sandbox name.

Changes require Linux or Windows. On Linux, the kernel and filesystem must support `RENAME_NOREPLACE` for new records and saved volume references. Other Unix systems support listings and previews without lock checks, so neither reports `busy` or `lock_error` there. Outside Unix and Windows, ownership cannot be verified. For an existing state directory, `list` exits 1 and previews report a blocker with exit 0.

### Recovering a sandbox record

Wait for changes to finish. Check the path in the skipped files or error message. The record size limit is 64 KiB.

- **Identity mismatch.** Leave the sandbox in place. Restore only from a trusted backup matching the backend, name and identifier. Otherwise ask the backend administrator to verify the sandbox and volumes. Repeat `prompt-jail list` before changing anything.
- **Damaged record.** Do not delete the original file. Restore an intact record from a trusted backup if possible. Otherwise check the backend for the sandbox and volumes. The filename suggests a name but cannot confirm the identifier. Match the backend's name and identifier labels to the record. If you cannot identify the sandbox or verify it is gone, leave the file.
- **Missing adapter.** Keep the record. Retry with an adapter once both labels match. Include `--volumes` only if you intend to remove volumes.
- **Interrupted creation.** Before publishing the record, `create` makes no backend call. A leftover `.pending-<name>` stays out of listings. The next write for that name clears it under the lock. If the record was published, verify both labels on the backend. To discard an incomplete sandbox and its volumes, run `prompt-jail delete <name> --volumes` and confirm.

**Manual recovery frees the name and creates no volume reference.** It leaves backend objects untouched. If you plan to retry `delete`, keep the record in place.

Before moving a record, match the backend's name and identifier labels to it. If the sandbox is gone, check the labels on any retained volumes or ask the backend administrator for help. Move the record outside the state directory only after verifying its identity and confirming the sandbox is gone. If either check fails, keep the file in place.

Save the name, backend and identifier if readable. Substitute the actual path and choose an unused destination in a private folder. Keep the moved file there as a backup.

On Unix, for `demo` in the default directory, run

```sh
mv -i "$HOME/.local/state/prompt-jail/sandboxes/sandbox-demo.json" "$HOME/sandbox-demo.json.backup"
```

On Windows, in PowerShell, run

```powershell
Move-Item -LiteralPath "$env:LOCALAPPDATA\prompt-jail\sandboxes\sandbox-demo.json" -Destination "$HOME\sandbox-demo.json.backup" -Confirm
```

Run `prompt-jail list` again to verify the result. After moving a record, `delete --volumes` cannot reach the original volumes and may target a [new sandbox](#reusing-a-sandbox-name).

## Changing a sandbox

With an adapter, `prompt-jail create demo --backend podman` records a stopped sandbox. Names use 1–40 lowercase letters, digits or hyphens, with no leading or trailing hyphen. Each creation gets a fresh identifier.

If `create` reports “No new record was created”, this attempt stopped before publishing a record. An existing record may still reserve the name. If creation fails after publication, check the rollback or recovery message before retrying.

With `--output json`, `create`, `start`, `stop` and `delete` print JSON only on success. If a change fails or is refused, stdout stays empty. Read the plain text on stderr for any completed steps and recovery advice.

A successful `prompt-jail start demo --output json` reports `"status":"running"` and a successful `prompt-jail stop demo --output json` reports `"status":"stopped"` after the final backend check. Previews omit `status`.

### If a sandbox is busy

On Linux and Windows, one command at a time can change a sandbox, including cleanup. Different names usually have independent locks. Rarely, two names share one. Other programs under your account can bypass locks. Avoid editing records during a change.

| Command | Lock behavior |
| --- | --- |
| `list` | Never waits. A busy row stays `unknown` and shows the identifier from the initial scan. If another command reused the name, that identifier can belong to the previous sandbox. When the lock file is present and free, the shared lock protects the read only. Status can change during backend checks. |
| `--dry-run` | Checks immediately, even for an unused name. Reports name conflicts separately. |
| `create`, `start`, `stop` | With an adapter, wait up to 10 seconds for the lock. |
| `delete` | Waits up to 10 seconds for the lock after confirmation. |

The first change that needs an exclusive lock creates an empty `.lock` file in the state directory. Even a refused `start` or `stop` can create it before checking the adapter. Listings, previews and the checks before delete confirmation never create it.

Without an adapter, commands report both the adapter problem and any lock problem immediately. A retry still needs a build with the required adapter. A busy row, preview or error can show an outdated identifier. Wait for the other command to finish and run `prompt-jail list` again. Use the identifier from the new listing once the lock is free. Only a record read under the lock can authorize a change.

### Before confirming deletion

`delete` checks the adapter, lock and any conflict with a saved volume reference before prompting. A busy lock stops the command immediately. For manual recovery after the lock clears, see `prompt-jail delete --help`.

After confirmation, `delete` [waits for the lock](#if-a-sandbox-is-busy) and rechecks the record before and after contacting the backend. If the record changed or became unreadable, the command leaves local files alone and reports any backend outcome. Keep the original identifier for volume lookup.

### Time limits

Without an adapter, a command reports a busy lock immediately. See [If a sandbox is busy](#if-a-sandbox-is-busy).

| Operation | Limit | On timeout |
| --- | --- | --- |
| `list` status checks | 5 seconds each, 15 seconds total | Rows stay visible as `unknown`. See [check_timeout and check_skipped](#unknown-status). |
| Wait for a lock with an adapter | 10 seconds | prompt-jail makes no backend change. Retry after the other command finishes. |
| Backend change including image downloads | 10 minutes after acquiring the lock | Check the outcome with `prompt-jail list` before retrying. |
| Status before and after `start` or before `stop` | 5 seconds each within the change limit | Check backend access and any cleanup result. |
| Cleanup after a failed `create` or `start` | 30 seconds | Verify both labels. [Check the record](#recovering-a-sandbox-record) or run `prompt-jail stop <name>` if still running. |
| Verify status after a stop attempt | 5 seconds | Check backend access and list again. |

Cleanup and the final stop check have independent deadlines even after Ctrl-C. A backend may impose a shorter timeout.

### Startup checks and interruptions

The adapter checks name and identifier during `start`, `stop` and `delete`. Before and after startup, `start` verifies both labels and the network. The agent container must connect only to its gateway. A stopped sandbox with a bad network stays stopped.

On startup failure or a failed network or identity check, prompt-jail verifies identity before trying to stop a running sandbox. If identity is uncertain, it warns that the sandbox may still be running and avoids stopping a possible replacement. Both cleanup and `stop` verify identity and status before reporting a stopped sandbox.

A backend error during `stop` still gives exit 1. Unless the backend reports an absent sandbox or a label mismatch, prompt-jail checks whether it stopped. Verify identity if the check fails. Retry `prompt-jail stop <name>` if still running.

Ctrl-C cancels the operation. Repeated interrupts cannot skip cleanup or the final check. An interrupted stop or delete may leave partial changes. A failed or interrupted backend deletion keeps the record. Check `prompt-jail list` and any remaining volumes before retrying.

## Deleting a sandbox and finding retained volumes

Preview with `prompt-jail delete demo --dry-run`. With an adapter, `prompt-jail delete demo` prompts on stderr and accepts `y` or `yes` on stdin, ignoring case. Any other answer or end of input cancels with exit 1, including in scripts.

- **Default.** Delete the running or stopped sandbox and keep its volumes. The record becomes `volume-reference.<name>.<backend>.<id>.json` in the same directory. The reference saves the backend and the name and identifier label values. The name is free for reuse. If neither sandbox nor volumes exist, only the record is removed.
- **With `--volumes`.** Remove the volumes and record without saving a reference. Shared folders on your workstation stay in place.

**Reference conflict.** The default delete never overwrites a reference. It checks in previews, before prompting and under the lock after confirmation. Even an absent sandbox may have retained volumes. A conflict keeps the active record. If the reference appeared during deletion, the sandbox might already be gone. Verify the reference, move it to a safe location outside the state directory and retry. The `--volumes` option skips this check because it saves no reference.

A completed delete distinguishes a sandbox it deleted from one already gone. With `--output json`, the result includes `backend`, `name`, `id` and the requested `remove_volumes` policy.

| Field | Meaning |
| --- | --- |
| `sandbox_deleted` | `true` if deleted, `false` if already gone |
| `retained_volumes_removed` | Appears as `true` only when the sandbox was gone and deletion removed its remaining volumes |
| `volume_reference` | Path to the file containing the saved label values, when created |

### Find saved label values

`prompt-jail list --volume-references` reads only local references, which ordinary `list` skips. Use it when a name is missing or reused. References cannot confirm which volumes still exist. JSON returns a `volume_references` array of `name`, `id`, `backend` and `path` objects, empty if none exist. In a partial listing, `record_errors` describes each skipped volume reference. The [listing error rules](#failed-listings) apply to references alone.

The saved `id` and `name` are label values. The adapter defines the label keys. Use backend tools to find the exact `id` and check that the sandbox name label matches `name`. If needed, ask the backend administrator for the label keys.

For “Damaged volume reference” (`damaged`), restore from a trusted backup if available. Check both labels in the restored reference against the backend. Without a trusted backup, keep the reference while you need its labels. Remove it only when you no longer need them. Backend volumes stay in place.

### Reusing a sandbox name

**After the record is gone, `prompt-jail delete demo --volumes` could delete a new sandbox named `demo`.** It cannot target the original volumes. A new sandbox gets its own volumes.

Both previews and real `create` attempts check `volume-reference.<name>.<backend>.<id>.json` files for that name. If creation fails, any hints appear on stderr with the error. Previews show blockers first. Run `prompt-jail list --volume-references` to include malformed filenames that `create` skips.

- `has_volume_references: true` indicates readable label values.
- `has_unreadable_volume_references: true` indicates a matching file failed validation or could not be read.

In a JSON preview or a successful JSON result, both fields can appear. When either is present, `volume_reference_advice` contains a sentence explaining how to list the saved references. The report omits fields with no findings.

If `create` cannot scan the state directory for references, it may omit these hints even when references exist. The lookup never reserves the name or changes the outcome of creation.

## Previewing changes

Add `--dry-run` to `create`, `start`, `stop` or `delete` to check local records, directory ownership and permissions, locks and adapter declarations without backend connections, prompts or changes.

**A printed plan exits 0 even when blocked.** Text starts with `Dry run:`. Blockers appear under `Cannot run now:`. In JSON, check `block_codes` before proceeding.

| JSON field | Meaning |
| --- | --- |
| `action`, `name` | Requested operation and sandbox |
| `id`, `backend` | Included when known |
| `dry_run` | `true` for a preview, `false` for a completed action |
| `remove_volumes` | Delete only, `false` unless `--volumes` was requested |
| `block_reason`, `block_details` | Main blocker and any further blockers or recovery steps |
| `block_codes` | All blocker codes, main reason first |

For example, `["adapter_unavailable","name_conflict"]` means the build lacks a usable adapter and the name is reserved. Adapter problems always come first. A misspelled recorded backend and a busy lock give `"block_codes":["adapter_unavailable","busy"]` and `"adapter_problem":"unrecognized_backend"`. An unknown `--backend` argument to `create` is a usage error (exit 2), even in a preview.

A delete preview shows the requested volume option even if the record is unreadable. It does not check whether volumes exist.

A name with no record gives `missing_record`. A conflicting saved reference gives `volume_reference_conflict`. Directory problems use `store_unreadable` or `store_unsafe`.

Run `prompt-jail list --help` for all preview codes, including [record errors](#skipped-records). See [unknown status](#unknown-status) for adapter and lock codes and [name reuse](#reusing-a-sandbox-name) for volume reference hints.
