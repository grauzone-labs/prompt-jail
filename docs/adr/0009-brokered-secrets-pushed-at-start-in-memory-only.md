---
status: accepted
---

# Brokered secrets are handed to the gateway at start and held in memory only

The vault and its key stay on the workstation, there is no daemon, and on Proxmox the gateway runs on a server that can restart without the workstation. `prompt-jail start` unlocks the vault and hands the brokered secrets to the gateway over the management channel; the gateway holds them in memory and loses them when it stops. This keeps the promise that credentials are stored only in the vault and never written to disk on a backend.

## Considered options

- **Persist them on the gateway's volume.** Rejected: a plain token at rest on the backend, which on Proxmox is a shared server.
- **Fetch on demand from the workstation.** Rejected: it needs a long-lived process on the workstation and stops Git whenever the workstation is offline.

## Consequences

- If a gateway restarts without the CLI, after a crash or a Proxmox node reboot, the sandbox has no Git access until the next `start`. The sandbox's status must show this state.
- Every `start` needs the vault unlocked: silent with an operating-system keychain, a prompt with a passphrase file.
- `secret rotate` and `secret withdraw` use the same channel to update a running gateway.
