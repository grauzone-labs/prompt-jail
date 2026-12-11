---
status: accepted
---

# The audit log has two sources, collected by the CLI

The concept promises a log of sandbox creation, every opening, credential use and SSH connections. The CLI knows about creation, grants and openings; only the gateway sees each brokered Git request, each SSH connection and each refused host name. The CLI appends its own actions to a log in the state store. The gateway appends runtime events to a small volume that only the gateway mounts, and the CLI collects them into the workstation log whenever it contacts the sandbox.

## Considered options

- **CLI events only.** Rejected: "every use is written to the audit log" is a runtime event; the promise would shrink to "every grant".
- **Live streaming to the workstation.** Rejected: it needs a listening process there.

## Consequences

- The audit volume is the one durable thing the otherwise stateless gateway has, and it is out of the agent's reach.
- The workstation log lags until the next CLI contact, and events are lost if the volume is deleted before collection.
- On Proxmox the server's administrator can read the audit volume.
- The credential broker's manual rotation keeps the previous audit file on the volume until it can be collected. The runtime collector in [#14](https://github.com/grauzone-labs/prompt-jail/issues/14) must preserve uncollected records and reclaim space after acknowledgement to support unattended Git broker operation in [#22](https://github.com/grauzone-labs/prompt-jail/issues/22). The manual command does not determine the collector's protocol.
