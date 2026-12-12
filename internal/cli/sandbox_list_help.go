package cli

import "github.com/grauzone-labs/prompt-jail/internal/sandbox"

const recordFilenameHelp = `Record files use sandbox-<name>.json. Files ending in .backup are ignored.`

const statePathHelp = `
` + recordFilenameHelp + `
A volume reference saves the name, identifier and backend after deletion.
Unix uses $XDG_STATE_HOME/prompt-jail/sandboxes (default base ~/.local/state).
Windows uses %LOCALAPPDATA%\prompt-jail\sandboxes. The default base is
AppData\Local under your home folder.
Unset or relative paths use the default. Relative paths trigger a warning
on changes, previews and successful lists.

For records and volume references, prompt-jail does not follow symbolic links.
Check that you own each file and it has one hard link. On Unix, "ls -ld" with
the file path shows its type, permissions, link count and owner.
If you cannot verify a path, ask your local system administrator for help.`

const backendHelp = `
Status and identity checks
An adapter connects prompt-jail to the backend. Labels hold the sandbox name
and identifier. The adapter defines the label keys.
` + labelKeyAdvice + `
If the name or identifier differs from the record, follow these steps.
` + identityAdvice

const listingFailureHelp = `
If a listing fails
Even with --output json, failures use plain text on stderr (exit 1, no stdout).
  [no_readable_records]  All records or all volume references failed to load.
  [store_unreadable]     Check the state directory and read access.
  [store_unsafe]         Check directory ownership and permissions.
  [list_cancelled]       Read partial results on stderr.`

// Include the codes in the binary so help matches the installed build
// even when the user has no checkout or access to the project website.
const statusHelp = `
JSON reference for "unknown" status. Read "status_reason" first.
  adapter_unavailable   See "adapter_problem" and "adapter_message".
  status_unverified     See "status_detail" for the failed or skipped check.
A lock keeps two commands from changing the same sandbox at once.
A busy lock can mean the name was reused. ` + sandbox.BusyIdentifierWarning + `
"status_detail" can be "busy" or "lock_error" for either "status_reason" value.
"status_message" is optional and explains the check.

Adapter problems (adapter_problem)
  missing               This build lacks the required adapter.
  unrecognized_backend  Check "prompt-jail backend list".
  invalid_registration  ` + sandbox.CorrectedBuildAdvice + `

Status checks (status_detail)
  busy               Wait, then run "prompt-jail list" to check the identifier.
  lock_error         Check .lock in the state directory above.
  not_found          Verify the sandbox is gone before clearing its record.
  identity_mismatch  Follow the identity checks above before any change.
  backend_error      Check backend access and permissions.
  check_timeout      Check backend access and retry.
  check_skipped      Run the listing again.

Preview blockers (block_codes)
  name_conflict                          A record already reserves this name.
  missing_record                         No local record has this name.
  volume_reference_conflict              A volume reference file already exists.
  adapter_unavailable, busy, lock_error  See the status guidance above.
  store_unreadable, store_unsafe         See the listing failures above.

Record errors (record_errors[].kind or block_codes)
  damaged              Check the file against a trusted backup.
  permission_denied    Check file and directory access.
  unsupported_version  ` + sandbox.VersionAdvice + `
  unsafe_file          Check the file type, owner, permissions and hard links.
  changed              Wait for changes to finish and retry.
  read_error           Check the file and storage device.`

const identityAdvice = `  1. Do not delete the sandbox. Wait for changes to finish.
  2. Restore only from a trusted backup matching the backend and both labels.
  3. If unsure, ask the backend administrator to check the sandbox and volumes.
  4. Run "prompt-jail list" again. Confirm the identity before any change.`
