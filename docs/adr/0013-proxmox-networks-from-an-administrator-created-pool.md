---
status: accepted
---

# On Proxmox, isolated networks come from a pool an administrator creates once

Each sandbox needs its own internal network, and on Proxmox creating and applying a network needs rights that a pool-scoped role cannot hold. The concept promises that prompt-jail changes nothing on the server and that its token is limited to a dedicated role and resource pool. An administrator therefore creates a fixed set of isolated networks once and grants the token the right to use them; each sandbox and each build container takes a free one and returns it on delete.

## Considered options

- **The token creates networks.** Rejected: the token could alter network configuration for the whole cluster.
- **One shared network plus the guest firewall.** Rejected: all sandboxes share one segment, isolation depends on every rule being right, and the firewall must be enabled cluster-wide, which affects other guests.

## Consequences

- The pool size caps the number of sandboxes and running build containers on that server.
- `doctor` must print the exact one-time steps for the administrator and verify the result.
