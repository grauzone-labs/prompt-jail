---
status: accepted
---

# Podman inside WSL 2 is a supported environment, not an adapter

The concept counted Podman inside WSL 2 as a fourth backend, driven from Windows. Every supported Windows machine already has WSL Containers, and Podman's behaviour inside WSL 2 is unverified. A user who prefers Podman runs the Linux build of prompt-jail inside their WSL distribution, where it uses the Linux Podman adapter unchanged; the Windows build supports WSL Containers only. That keeps a path for users who do not want a Docker engine, at the cost of a test job, not an adapter.

## Considered options

- **A full fourth adapter** driven from the Windows build. Rejected: the most unknowns for the least unique value.
- **Drop it from phase 1.** Kept as the fallback if the hands-on check of Podman's networks inside WSL 2 fails.

## Consequences

- Three adapters, four supported environments.
- Inside WSL the vault key falls back to a passphrase file, and the Windows wizard and `doctor` do not manage this setup.
