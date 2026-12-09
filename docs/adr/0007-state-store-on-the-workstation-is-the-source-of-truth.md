---
status: accepted
---

# The state store on the workstation is the source of truth for a sandbox

The concept refers to "the sandbox configuration" as the place where versions, runtime changes and forwardings are recorded, without saying where it lives. We keep one record per sandbox in a state store on the workstation. `sandbox.yaml` is read by `create` and written by `export`, and is not read again. Commands are imperative, and a stopped sandbox can be listed, inspected and exported without starting anything, in the same way on every backend.

## Considered options

- **The definition file is the truth,** reconciled Terraform-style. Rejected: a file edited both by hand and by commands needs a full reconcile engine and invites drift.
- **The record travels with the sandbox** on the backend. Rejected: container labels are fixed at creation on Podman, and reading a file on a volume needs a running container.

## Consequences

- A sandbox is managed from the workstation that created it.
- A lost state directory orphans the sandbox. Backend objects carry a name and identifier label so that a later adoption command is possible.
- The gateway receives a derived copy of its rules at `start`.
