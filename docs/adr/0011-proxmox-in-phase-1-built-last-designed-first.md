---
status: accepted
---

# Proxmox is a phase 1 backend, built last and designed in first

The concept lists Proxmox among the phase 1 backends and also excludes "remote execution". We keep Proxmox in phase 1, build it after Linux Podman and WSL Containers, and design the backend interface for it from the first day, because it is the only backend that breaks the local assumptions: no folder shared from the workstation, no local loopback and a second image format. If the interface only ever saw local backends, those assumptions would leak into the core. The non-goal becomes "no hosted or cloud execution".

## Considered options

- **Build it in parallel** as an equal from the first slice. Rejected: it carries the most unverified facts and the heaviest test cost and would block the first usable release.
- **Defer it to phase 2.** Rejected: it would turn Proxmox into a later rewrite of the core.

## Consequences

- Backends declare capabilities, and the core refuses clearly when one is missing.
- The project reaches a remote sandbox repository-first: `--repo` clones through the credential broker onto a volume, and work flows back by push. Sharing a folder from the workstation is a capability of the local backends only; on Proxmox, bind mounts are in any case reserved for `root@pam`. Continuous sync was rejected because it needs a long-lived process and replicates a faulty agent's deletions; a network mount was rejected because it gives the sandbox a connection back into the workstation.
- Uncommitted local work does not reach a Proxmox sandbox.
- "The same definition file on every backend" holds for files that take their project from a repository.
