---
status: proposed
---

# Preserve credential broker events until collection

The gateway can run while the workstation is offline ([ADR 0010](0010-audit-log-from-two-sources.md)). The credential broker reserves separate space for credential use, out-of-scope requests and other refusals so that a flood of invalid requests cannot consume the space needed for credential use. If the gateway cannot sync the required event to disk, it returns 503 and sends nothing to the Git provider.

## Consequences

- The credential broker owns one file on the audit volume. Other runtime event sources can use separate files with the same locking and rotation rules.
- Rotation keeps one archive alongside the active file. Overwriting an uncollected archive would lose records, and an unlimited series of archives could fill the volume.
- Collection must preserve the archive until acknowledgement and free the slot before the next rotation. Until then, a full allowance can interrupt Git access.
