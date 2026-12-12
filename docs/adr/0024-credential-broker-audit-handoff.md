---
status: proposed
---

# Preserve credential broker events until collection

The gateway can run while the workstation is offline ([ADR 0010](0010-audit-log-from-two-sources.md)). The credential broker reserves separate space for credential use, out-of-scope requests and other refusals so that a flood of invalid requests cannot consume the space needed for credential use. If the gateway cannot sync a required event to disk, it returns 503 and sends nothing to the Git provider.

## Considered options

- **Continue without an audit record.** Rejected because the workstation would have no record of a credential use.
- **Overwrite the previous archive.** Rejected because the workstation may still need to collect those records.
- **Keep an unlimited series of archives.** Rejected because a busy sandbox could fill the audit volume.

## Consequences

- The credential broker owns one file on the audit volume. Other runtime event sources can use separate files with the same locking and rotation rules.
- Rotation preserves one archive. Collection must preserve it until acknowledgement and free the slot before the next rotation. The collector may encounter an incomplete final line after a failed write.
- Until [issue #14](https://github.com/grauzone-labs/prompt-jail/issues/14) delivers collection, a full allowance can stop Git until someone rotates the file manually. A second rotation requires the administrator to collect the first archive. This availability cost protects the record of credential use.
- A compact count of blocked requests can survive an abrupt stop through a Linux user extended attribute. The count belongs to one file and allowance. A completed summary advances that allowance's byte count and invalidates the saved count.
