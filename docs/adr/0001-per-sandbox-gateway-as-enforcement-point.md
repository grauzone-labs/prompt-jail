---
status: accepted
---

# A gateway container beside every agent container is the enforcement point

Phase 1 promises a per-sandbox allow-list, a credential broker for Git, an audit log of credential use and forwardings that survive restarts, yet it has no background service on the workstation. We put a prompt-jail-owned gateway container into every sandbox: the agent container sits on an internal network without a route out, and the gateway is its only peer. It asks each backend for one narrow capability, an internal network with one peer that is also attached to an outbound network, and keeps Proxmox sandboxes working while the workstation is offline.

## Considered options

- **One daemon on the workstation** that all sandbox traffic passes through. Rejected: it pulls the phase 2 daemon forward, makes the CLI stateful, and stops Git in a Proxmox sandbox whenever the workstation is offline.
- **Each backend's own firewall** plus a separate broker process on the workstation. Rejected: rules by IP address cannot express an allow-list of host names faithfully, and it would be three separate implementations.

## Consequences

- A sandbox is two containers internally.
- "The token stays on the host" weakens to "the token stays in the gateway, outside the agent container"; on Proxmox that is on the server.
- The decision rests on network behaviour confirmed from documentation only. A failed hands-on check on Podman, WSL Containers or the Proxmox network reopens it (see 0023).
