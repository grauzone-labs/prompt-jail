# Sandbox lifecycle

This version can list records and preview changes. It has no backend adapters yet. The sections on changing sandboxes explain what the previews mean.

Once an adapter is available, `create` records a stopped sandbox. Use its name with `start`, `stop` and `delete`. Names use 1–40 lowercase letters, digits or hyphens, with no hyphen at either end. Each new sandbox gets a separate identifier, even if you reuse its name.

A sandbox has two containers. The agent container runs the coding agent. The gateway is the only container with an outside network connection.

## Listing sandboxes

`prompt-jail list` reads the [state store](../CONTEXT.md#configuration-and-state) without starting sandboxes. It shows `running` if either container runs, `stopped` if both are stopped, and `unknown` if the build lacks the adapter or prompt-jail cannot verify the recorded sandbox from its backend. `prompt-jail list --output json` returns a JSON object with a `sandboxes` array. Each entry contains `name`, `id`, `backend` and `status`.

For each `unknown` status the table shows a reason. Advice or a diagnostic for that sandbox follows below the table. JSON gives the reason in `status_reason`. If this build has no usable adapter, the reason is always `adapter_unavailable` and `adapter_problem` explains why. With a usable adapter, the reason is `status_unverified` and `status_detail` identifies the failed or skipped check. Both reasons can include a `status_message`.

| `status_reason` | `status_detail` | What to check |
| --- | --- | --- |
| `adapter_unavailable` | Omitted | Check `adapter_problem` and follow the steps below. |
| Either reason | `busy` | Another command holds the lock this name uses. Wait for it to finish and run `prompt-jail list` again. |
| Either reason | `lock_error` | The lock could not be checked. Verify that `.lock` is a regular file with the [required permissions](#state-directory-and-recovery). |
| `status_unverified` | `not_found` | The backend could not find the sandbox. If it is gone, use `prompt-jail delete <name>` to clear its record. Confirm only if the identifier in the prompt still matches the listing. |
| `status_unverified` | `identity_mismatch` | Compare the sandbox name and identifier labels on the backend with the record. Do not delete the sandbox. Follow the identity checks in `prompt-jail list --help`. |
| `status_unverified` | `backend_error` | Read `status_message` for the public diagnostic. If none is available, check the service and your permissions, then look up the identifier in the backend logs. Once you have checked access, run `prompt-jail list` again. |
| `status_unverified` | `check_timeout` | The check started but ran out of time. `status_message` says “The status check timed out.” Check that the backend is responding, then run `prompt-jail list` again. |
| `status_unverified` | `check_skipped` | The listing reached its 15-second limit before this check started. The row still appears and `status_message` explains why the status is unknown. Run `prompt-jail list` again. |

A lock problem adds `status_detail` even when the adapter is unavailable. For example, a busy lock on a record with no adapter gives `"status_reason":"adapter_unavailable"`, `"adapter_problem":"missing"` and `"status_detail":"busy"`. Waiting for the lock only resolves the lock problem.

The `adapter_problem` field has three possible values and is omitted when an adapter is available.

- `missing` means the backend is known but this build has no adapter for it. Use the backend's management tools to look up the identifier and compare the sandbox name with the record.
- `unrecognized_backend` means the backend name is unknown to this build. Run `prompt-jail backend list` to check the spelling. Compare the record with a trusted backup and ask the backend administrator to verify the identifier and name before [manual recovery](#recovering-a-sandbox-record).
- `invalid_registration` means the build registered the adapter incorrectly. Use a corrected build.

A record file reserves its sandbox name even when the file is unreadable. If `create` reports a conflict, look for the path in the skipped records or error report as well as the sandbox name in the table.

A partial listing exits 0. In text mode, `list` reports skipped records and their paths on stdout after the table. In JSON, each entry in `record_errors` has a `path`, a `kind` and a `message`. The report omits `record_errors` and `record_advice` when empty. For an empty store, the text result shows the directory checked. JSON returns `{"sandboxes":[]}`.

| Record error kind | Text label | What to do |
| --- | --- | --- |
| `damaged` | Damaged record | Follow the shared `record_advice` and the recovery steps below. |
| `permission_denied` | Cannot read record | Check that your account can read the file and enter its parent directories. |
| `unsupported_version` | Unsupported version | Use a build that supports the reported schema version. |
| `unsafe_file` | Unsafe file | Check the file against a trusted copy and verify its owner, write permissions and hard links. |
| `changed` | Record changed | Wait for other lifecycle changes to finish and run `prompt-jail list` again. |
| `read_error` | Read error | Check the file and storage device before retrying. |

If the store or all its records fail to load, or you cancel the listing, `list` exits 1 and leaves stdout empty. Even with `--output json`, failures use plain text on stderr. Any findings appear before the final `prompt-jail:` error line.

| Error tag | What to do |
| --- | --- |
| `[no_readable_records]` | Every record failed to load. Check the skipped files and follow the advice above the error. |
| `[store_unreadable]` | Check the state directory path, permissions and parent directories. |
| `[store_unsafe]` | A directory failed a safety check. Follow the advice in the error. |
| `[list_cancelled]` | The listing was interrupted. Run it again for a complete result. |

Each backend status check has up to 5 seconds. The checks together have 15 seconds. Once that time runs out, remaining records still appear with an unknown status and a message explaining which checks were skipped. If a check times out, `list` reports that sandbox as `unknown` with `status_detail` set to `check_timeout` and continues to the next record. Ctrl-C cancels the listing. Any records read so far appear on stderr in plain text. Checks that did not finish appear as `unknown` with “check skipped”.

## State directory and recovery

On Unix, including Linux and macOS, records live under `$XDG_STATE_HOME/prompt-jail/sandboxes`, with `~/.local/state` as the default base. On Windows they live under `%LOCALAPPDATA%\prompt-jail\sandboxes`, with `AppData\Local` in your home directory as the default base. Use an absolute path for either variable. An unset or relative value selects the default. For a relative value, prompt-jail warns on stderr before a change or preview. For `list`, it warns only when the listing succeeds. The warning shows the directory in use.

Use a private path you control. Your account must own the state directory, records and `.lock` file. The same write restrictions apply to all three. Records, volume references and the lock file must each have just one hard link. If a file fails these checks, verify it against a trusted copy before correcting its permissions.

- **Unix** — Remove group and other write access to the state directory. Use parent directories owned by your account or root. The program refuses shared writable parents unless the sticky bit or a private ancestor protects the path.
- **Windows** — Choose a path without junctions or other reparse points. Parent directories must belong to your account, administrators, the system or TrustedInstaller. Restrict write access to your account, administrators and the system. The program refuses unfamiliar access rules and permissions that let other accounts write files or replace path components, even if another rule denies access.

Lifecycle changes require Linux or Windows. On Linux, the kernel and filesystem must support `RENAME_NOREPLACE` to publish a record or save a volume reference without overwriting an existing file. On other Unix systems, including macOS, you can list records and preview lifecycle changes. Outside Unix and Windows, prompt-jail refuses to open an existing store because it cannot verify ownership. In that case, `list` exits 1 and lifecycle dry runs report the blocker with exit 0.

### Recovering a sandbox record

If another process is changing this sandbox, let it finish. Run `prompt-jail list` and check the record path. Each record must be a regular file of at most 64 KiB.

- **Identity mismatch** — Leave the sandbox in place. Restore the record from a trusted backup only if the backup confirms the name and identifier on the backend. Otherwise, ask the backend administrator to verify the sandbox and its volumes. See `prompt-jail list --help` for the checks.
- **Damaged record** — Restore a trusted backup if possible. Without a backup, check the sandbox and its volumes on the backend before deciding whether to archive the file.
- **Missing adapter** — Keep the record to retry the command when an adapter is available and both labels match. If you also want to remove volumes, retry `prompt-jail delete <name> --volumes` only when an adapter is available and you have verified the sandbox name and identifier. If the backend tools need label keys, ask the backend administrator to check both values.
- **Interrupted creation** — If a record remains, verify the name and identifier on the backend. When both the sandbox and its volumes are absent, a default delete clears the record without saving a volume reference. To discard the incomplete sandbox and its volumes, run `prompt-jail delete <name> --volumes` and confirm.

**Manual recovery frees the name and creates no volume reference.** Moving a record leaves any backend objects in place. After the move, `delete --volumes` cannot reach the original volumes and could target a new sandbox with the same name.

Only archive the record if you have verified that the sandbox is gone. Save the name, backend and identifier if you can read them. If you cannot verify the identity from a trusted source, leave the sandbox record in place and ask the backend administrator for help. Use the actual path from the error in place of the example below. Choose a new destination in a private folder outside the state directory. Keep the archived record in case you need to restore it.

On Unix, for a record in the default location, run

```sh
mv -i "$HOME/.local/state/prompt-jail/sandboxes/sandbox-demo.json" "$HOME/sandbox-demo.json.backup"
```

On Windows, in PowerShell, run

```powershell
Move-Item -LiteralPath "$env:LOCALAPPDATA\prompt-jail\sandboxes\sandbox-demo.json" -Destination "$HOME\sandbox-demo.json.backup" -Confirm
```

Run `prompt-jail list` again to verify the result.

## Changing a sandbox

Commands that change the same sandbox run one at a time, including cleanup. Changes to different names can proceed independently. Leave the shared `.lock` file in the state directory. A hash of each name selects one byte to lock. If two names happen to select the same byte, they share the lock and may report it as busy. The file stays empty even as names change.

The lock coordinates prompt-jail commands. Other programs running under your account can bypass it. Leave records in place and avoid editing them during a change, including while a command is waiting for the backend.

On Linux and Windows, `list` checks each name's lock without waiting. A sandbox whose lock is busy stays in the listing with status `unknown`, and the backend receives no status request for it. If this build also lacks an adapter, the listing shows both problems.

A preview of `start`, `stop` or `delete` reports a busy lock along with any missing adapter. Leave the record in place while the lock is busy.

When no adapter is available, `start` and `stop` report both problems immediately. With an adapter they wait for the lock. Only the record read under the lock can authorize a change.

A real `delete` stops before prompting for a busy name. If the lock clears but the adapter is missing, see `prompt-jail delete --help` for manual recovery. After confirmation, `delete` takes the lock and verifies that the record still matches the one you confirmed. It checks the record again after the backend call. If its identity changed or the file can no longer be read, the command reports the backend outcome and leaves the local files alone. Keep the original identifier from the message for any volume lookup.

| Operation | Time limit | What to do if it expires |
| --- | --- | --- |
| Wait for the lock | 10 seconds | Retry after the other command finishes. |
| Change the sandbox on the backend, including image downloads | 10 minutes | Run `prompt-jail list` to check the outcome before retrying. |
| Clean up a failed create or start | 30 seconds | Verify the name and identifier on the backend. After a failed start, the sandbox may still be running. Run `prompt-jail stop <name>` once you verify its identity. For a failed create, see [Recovering a sandbox record](#recovering-a-sandbox-record). |
| Verify status after a successful stop | 5 seconds | Check backend access and run `prompt-jail list` again. |

The change limit starts after the command acquires the lock. Cleanup and the final check after a successful stop have independent deadlines, even if you press Ctrl-C. A backend can also report its own timeout.

The adapter checks the recorded name and identifier as part of each start, stop and delete operation. Before and after starting a sandbox, `start` checks that the backend reports the recorded name and identifier and verifies the reported network. The agent container must connect only to its gateway. A stopped sandbox with a bad network stays stopped.

If startup fails, a running sandbox fails a network check, or the identity check after startup fails, prompt-jail rechecks the identity before trying to stop the sandbox. Both `stop` and cleanup after a failed start verify the identity and status again before reporting that the sandbox stopped. If the cleanup check cannot confirm the recorded identity, prompt-jail warns that the sandbox may still be running and avoids stopping a possible replacement.

Ctrl-C cancels the operation and still allows cleanup to finish. An interrupted stop or delete may leave the backend partly changed. Run `prompt-jail list` to see whether the sandbox is running. After an interrupted delete, also check the backend for remaining volumes before retrying.

## Deleting a sandbox and finding retained volumes

`prompt-jail delete demo` asks for `y` or `yes` on standard input, including in scripts. The letter case does not matter. End of input or any other answer cancels with exit code 1.

Delete works on running and stopped sandboxes. If the sandbox was already gone, the message reports that the record was removed. Otherwise it reports that the sandbox was deleted. By default, it keeps the volumes on the backend and renames the active record to `volume-reference.<name>.<backend>.<id>.json` in the same directory. This file preserves the labels for later lookup, even if you reuse the name. The default `list` skips this file, and the name is free for reuse.

A saved reference is never overwritten. The default delete checks for an existing reference in a preview, before prompting and again under the lock after confirmation. A conflict at any of these checks blocks deletion. The `--volumes` option skips the reference check because it saves no reference. If the file appears during deletion, the sandbox may already be gone. A reference conflict leaves the active record in place. Verify the existing reference, move it to a safe location outside the state directory, then retry `prompt-jail delete <name>` to save the reference.

Use `--volumes` during deletion to remove the volumes and active record without saving a reference. Reusing the name creates a new sandbox with its own volumes. Shared folders on your workstation stay in place.

If deletion is blocked because the adapter is missing, see [Recovering a sandbox record](#recovering-a-sandbox-record). To preview the volume policy, run `prompt-jail delete demo --dry-run`.

With an adapter, the confirmation prompt goes to stderr. On success, `prompt-jail delete <name> --output json` reports the sandbox's `backend`, `name` and `id`. The `remove_volumes` field is `true` with `--volumes` and `false` by default. Only completed commands report outcomes.

- `sandbox_deleted` is `true` if the command deleted a sandbox and `false` if the sandbox was already gone.
- `retained_volumes_removed` appears with value `true` only if the sandbox was already gone and the command removed its remaining volumes.
- `volume_reference` gives the path to the saved file when the command kept volumes and saved their labels.

If `delete` reports that the name is no longer recorded, run `prompt-jail list --volume-references` to look for labels saved by an earlier deletion. This reads only local files, even if a new sandbox now has the same name. The references cannot confirm which volumes still exist. A damaged reference appears as “Damaged volume reference” with JSON kind `damaged`. You can remove a reference file once you no longer need its labels.

With `--output json`, this listing returns a `volume_references` array of objects with `name`, `id`, `backend` and `path`. It returns an empty array when no references exist. The [listing error rules](#listing-sandboxes) apply to the references alone, with `volume_references` in place of `sandboxes`.

The saved `id` and `name` are label values. The adapter defines the label keys. Use the backend's management tools to look for the exact `id` and check that the sandbox name label matches `name` too. If those tools require a key, consult the adapter documentation or ask the backend administrator to look up both values.

Once the record is gone, `prompt-jail delete demo --volumes` cannot target the original volumes and could delete a new sandbox named `demo`.

## Previewing changes

A lifecycle dry run previews the plan, reads sandbox records and checks adapter availability. It checks the ownership and write permissions of an existing state directory just as a real command does. It reads adapter declarations locally and skips backend connections, changes and prompts. Text begins with `Dry run:` and shows `Cannot run now:` if the checks detect a blocker, such as a missing adapter or a conflicting record. A lifecycle dry run exits 0 when it can print a plan, even if it reports a blocker.

With `--output json`, `create`, `start`, `stop` and `delete` return `action` and `name`, plus `id` and `backend` when known. `dry_run` is `true` for a preview and `false` for a completed action. A blocked preview includes the main reason in `block_reason`. When there are further blockers or recovery steps, `block_details` lists them as separate strings. Delete also reports `remove_volumes`, the requested volume policy, in both previews and completed results.
