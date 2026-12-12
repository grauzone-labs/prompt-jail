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

## Gateway audit decisions added in issue #10

- The gateway stops forwarding if it cannot write an outbound audit event. In `full` mode without `--audit-events`, the gateway writes events to stderr and treats a write that takes longer than one second as a failure. This can stop a gateway when terminal output is paused, but keeps shutdown bounded and prevents forwarding without an audit event.
