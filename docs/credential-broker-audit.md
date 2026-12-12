# Credential broker audit file

This reference is for people running the gateway. For setup and token management, see the [credential broker guide](credential-broker.md).

The gateway appends Git events as JSON lines. Each event has a schema `version` (currently 1), a UTC timestamp (`at`) and an `event` name. The validated repository URL is `destination`, and `operation` is `info/refs`, `git-upload-pack` or `git-receive-pack`.

| Event | When it is written | Additional fields |
| --- | --- | --- |
| `git-credential-use` | About to contact the provider with a token | `requestId`, `provider`, `destination`, `operation` |
| `git-credential-result` | A provider request finished | `requestId`, `result` |
| `git-refused-destination` | Host or organisation is outside the configured scope | `destination`, `operation` |
| `git-refused-missing-token` | Connected provider has no token | `provider`, `destination`, `operation` |
| `git-refused-invalid` | Request does not match the Git endpoint | `host`, if the host name could be validated |
| `git-audit-allowance-full` | The broker must return 503 because an event will not fit in its allowance | `allowance` |
| `git-audit-capacity-summary` | Rotation or orderly shutdown after requests failed for lack of audit space | `allowance`, `blockedRequests`, `recentDestinations` when known |

Match a result to its credential use by `requestId`, even across a rotation. The `result` uses the [provider result labels](credential-broker.md#provider-results). The gateway saves results on a best-effort basis so Git can finish without waiting. A missing result means the outcome is unknown. A Git response can still report a failed operation.

## Capacity and warnings

The audit file holds up to 16 MiB. It contains no authorization headers or request bodies. Each allowance reserves 16 KiB for a capacity marker and a shutdown summary.

| Allowance in audit events | Field in `broker status` | Space | Requests |
| --- | --- | --- | --- |
| `credential-use` | `credentialUse` | 12 MiB | Credential use and provider results |
| `destination-refusals` | `destinationRefusals` | 3 MiB | Requests outside the connected scope |
| `other-refusals` | `otherRefusals` | 1 MiB | Malformed requests and requests for a Git provider with no token |

Warnings use the allowance name from the event with spaces in place of hyphens. For example, `credential-use` appears as “credential use”.

At 400 bytes per credential-use and result pair, the credential-use allowance holds about 31,000 requests. Actual capacity depends on the lengths of repository addresses. A single Git command can make several requests.

The gateway admits four requests per second in total for connected Git providers, including those without a token, and another 20 per second for malformed and out-of-scope requests combined. Excess requests wait before the gateway reads a token or writes an audit event. Management commands can still run.

At startup, the gateway prints the same audit warnings as `broker status` on standard error. While running, it warns when usage reaches 80% of an allowance and again when an event first fails to fit. At 80%, the warning includes the remaining bytes before the reserve. Warnings contain no request data. The gateway also warns when it detects a new audit fault. A listening Git endpoint can still return 503.

An agent can deliberately fill an allowance even with these limits. Repeated requests within scope can stop Git access for every connected provider. Repeated out-of-scope requests can exhaust individual refusal logging. The gateway records a capacity marker and returns 503 for affected requests until rotation. Other allowances remain available. The gateway always syncs credential use to disk before contacting a provider.

For a full allowance, `blockedRequests` counts requests blocked since the last summary for that allowance, or since the first request that failed to fit if there is no summary. The total includes requests with no identifiable destination. Where available, `recentDestinations` counts requests for the eight most recent distinct repository URLs or validated host names, most recent first. A destination's count starts again if it drops off the list and returns.

When there are blocked requests to report, rotation writes a summary to the new file and orderly shutdown writes one to the active file. After either summary, the count starts at zero. Repeated restarts without rotation can use up the reserve and cause a shutdown write error.

After a crash, the total survives if the filesystem saved the extended attribute. The list of recent destinations starts empty. A restart preserves the exhaustion marker.

## Recover Git access

If Git reports an audit failure, run `broker status` and check the `audit` object.

- If `moved: true`, the active file was moved, replaced or deleted. Restore the original file to its configured path to resume logging without restarting.
- **If the file was deleted, keep the gateway running. Stopping it can lose the only copy.** Leave the path vacant and [rotate](#rotate-the-audit-file) while the gateway still has the file open. The gateway copies the records into the archive and creates a new active file. It refuses to overwrite a replacement file.
- If an allowance shows `countSyncFailed: true`, check free space, disk errors and support for user extended attributes. The total may be incomplete after a crash. Rotate to save the available counts. The affected requests still fail with 503.
- If `recoveryPending: true`, an interrupted rotation may have left the only copy of deleted records in `.recovery` or a summary in `.next`. Ask the administrator of the audit volume to preserve these files and move them aside before rotating. They may be incomplete.
- If `archiveCheckFailed: true`, check access to the audit directory before relying on `archivePending`.
- If `directorySyncPending: true`, check whether the filesystem can sync the audit directory. Git requests retry that sync and return 503 while it continues to fail.
- An audit `problem` blocks Git while DNS and forwarding continue. Check for malformed records, unsupported versions or events, or a file over 16 MiB. The gateway trims an incomplete final line on startup. If a sync fails after a write, it attempts to roll back the append and refuses the request.
- If no problem or exhausted allowance appears, check free space and write permissions on the audit volume. Once writes succeed again, the next request can proceed without rotation.

## Rotate the audit file

If `archivePending: true` appears in status, collect the previous file and move it off the audit volume before rotating again. On Proxmox, ask the server administrator to do this. The gateway retains only one archive and never overwrites it.

For an exhausted allowance or an audit `problem`, use `broker rotate-audit` through the management channel. It preserves the previous file and keeps tokens in memory.

```sh
podman exec example-gateway \
  prompt-jail-gateway broker rotate-audit /run/prompt-jail/credentials.sock
```

The command prints the archive path, which ends in `.previous`. If a crash leaves the active path and archive pointing to the same file, startup removes the redundant archive link and resumes appending to the active file.

If the gateway installs a new file but cannot confirm the directory change reached disk, the command prints the archive path and warns on standard error. Check `directorySyncPending` before using Git.

If rotation fails before it prints an archive path, check for an uncollected archive or a replacement at the active path. Check disk space, filesystem I/O errors and directory write permissions. The filesystem must support hard links and directory sync. Recovery of a missing file also requires an atomic rename that refuses to overwrite an existing file.

## Unattended collection

The credential broker writes its own file on the audit volume. The proposed handoff leaves room for separate files for other runtime events such as refused host names and SSH connections. [Proposed audit handoff](adr/0024-credential-broker-audit-handoff.md)

Before [#22](https://github.com/grauzone-labs/prompt-jail/issues/22) enables unattended use of the credential broker, [#14](https://github.com/grauzone-labs/prompt-jail/issues/14) must provide collection and acknowledgement through the management channel. The collector needs to check `archivePending` and the per-allowance `exhausted` flags, preserve uncollected records and reclaim space after acknowledgement.

The workstation CLI will collect runtime events into its audit log and record the developer's actions, including token handover, replacement, withdrawal and audit rotation. Today the gateway does not record manual `put`, `delete` or `rotate-audit` commands. [ADR 0010](adr/0010-audit-log-from-two-sources.md)
