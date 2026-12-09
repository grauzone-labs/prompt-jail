---
status: accepted
---

# Podman and WSL Containers are driven through their command-line tools

Podman can be driven through its API socket or its command; WSL Containers offers a command and a software kit without a Go binding. prompt-jail calls `podman` and `wslc` for lifecycle, networks, volumes and builds, and uses their native exec for `shell`, `exec` and file copies. Nothing extra has to run, the binary stays small, and both backends are integrated in one style.

## Considered options

- **Podman's REST API.** Rejected: the socket service is one more setup step and a standing local service, and the Go bindings pull in a large dependency tree.
- **The helper's management endpoint for commands on every backend.** Rejected: the local runtimes already handle interactive terminals, signals and exit codes well.

## Consequences

- prompt-jail parses command output, so it pins the versions it supports and uses machine-readable output where it exists.
- There are two ways to run a command in a sandbox, native exec locally and the management channel on Proxmox, hidden behind one adapter operation.
- The native WSL container API in phase 3 stays a possible replacement for the `wslc` command.
