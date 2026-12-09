---
status: accepted
---

# On Proxmox the CLI manages a sandbox over SSH through the gateway

The Proxmox API has no way to run a command in an LXC container, and consoles are documented as unavailable to API tokens. Yet `shell`, `exec`, handing secrets to the gateway and copying installs into the sandbox need one. prompt-jail generates a per-sandbox management key, keeps it in the vault and sets it at creation through the API. The CLI connects to the gateway and reaches the helper's management endpoint in the agent container through it. User-facing SSH stays a separate feature that is off by default.

## Considered options

- **A custom control service** with its own mutually authenticated protocol. Rejected: designing and securing our own remote-execution protocol.
- **Node-level access** (SSH or `root@pam` on the node). Rejected: it contradicts the limited token and most administrators will not grant it.

## Consequences

- "SSH is off by default" becomes "no user-facing SSH by default": a management endpoint always runs in a Proxmox sandbox.
- The first connection is authenticated by a one-time secret passed into the new container through the API, whose certificate is verified; afterwards the gateway's host key is pinned in the state store. Whether the API offers a clean way to pass that secret is unverified. If it does not, the fallback is trust on first use, stated openly in the documentation. A host key baked into a template per sandbox was rejected because it undoes the shared template.
- The local backends keep their runtime's native exec (see 0015).
