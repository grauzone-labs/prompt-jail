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

## Stop on audit failure and preserve incomplete records

Issue #10 adds a stderr fallback for the standalone gateway when it runs without the audit volume. Sandbox collection still requires an event file on the volume described above.

- The gateway stops forwarding if it cannot write an outbound audit event. In `full` mode without `--audit-events`, the gateway writes events to stderr and treats a write that takes longer than one second as a failure. This can stop a gateway when terminal output is paused, but keeps shutdown bounded and prevents forwarding without an audit event.
- After an audit file write fails, the gateway waits at most one second to report the failure on stderr. This can lose the diagnostic if nobody reads stderr, but an undrained pipe cannot prevent shutdown.
- With `--audit-events`, the gateway needs read access to check the final byte and write access to append. It refuses to start if a nonempty file lacks a final newline. This preserves a partial record for inspection. For a manually managed file, move it aside and restart the gateway with a new file. Recovery on the gateway-only audit volume belongs to [issue #14](https://github.com/grauzone-labs/prompt-jail/issues/14).
- Each gateway needs its own event file. Otherwise a second writer could append to a partial record after checking the file at startup. On Unix except AIX, the gateway takes an exclusive, nonblocking advisory lock before checking the final byte and holds it until close. Failure to acquire the lock prevents startup. On AIX and non-Unix systems, the operator must enforce single ownership because the gateway skips locking.

## Inbound access

An `egress` event records a permitted outbound attempt by the agent container under [ADR 0002](./0002-dns-steered-egress-filtered-by-host-name.md). A tool request or user-facing SSH connection originates on the workstation. The gateway dials the agent container to serve it, so neither the reverse proxy nor the relay emits an `egress` event, even in `full` mode. This keeps tool names and access credentials out of outbound records.

Individual tool HTTP requests produce no runtime audit event. A single page load can fetch many resources, and recording their URLs could expose private paths and query parameters. The auditable opening is the tool route. [Issue #14](https://github.com/grauzone-labs/prompt-jail/issues/14) covers the CLI recording when it opens or closes that route, the gateway recording each user-facing SSH connection as a separate runtime event, and collection on the workstation.

An outbound audit failure still stops the entire gateway and closes inbound connections.
