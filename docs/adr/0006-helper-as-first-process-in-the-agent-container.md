---
status: accepted
---

# A prompt-jail helper runs as the first process in the agent container

Tools with web interfaces, optional database servers and the management endpoint must run alongside the agent, on OCI containers that normally run one process and on LXC containers that normally boot a full init system. A small Go helper from this repository runs as the first process on every backend. It starts and stops the services that definitions declare, reports their state to the CLI and serves the management endpoint itself. It runs as root while agents do not, so an agent cannot change which services run.

## Considered options

- **A stock supervisor** with generated service files. Rejected: a second configuration format and no place for the management endpoint.
- **systemd everywhere.** Rejected: it needs extra privileges and mounts in rootless OCI containers, its behaviour in WSL Containers is unverified, and it adds a large surface visible to the agent.
- **Backend-native** (systemd on Proxmox, a minimal init elsewhere). Rejected: every service definition would need two forms.

## Consequences

- A second piece of own security-relevant code next to the gateway, with the duties of a first process.
- Software that expects systemd needs its start command written into its definition.
- Database servers run inside the agent container as supervised services under their own user, with data on a volume. A sandbox stays at exactly two containers; a server in its own container moves to phase 3.
