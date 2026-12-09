---
status: accepted
---

# A hands-on network check on every backend gates any stable release

The gateway design and several decisions that depend on it were confirmed from documentation, API descriptions and source code only, and the Windows 11 machine and Proxmox node needed to try them are planned but not available. The Podman part of a throwaway network check and the first slice on Linux Podman start now; the Windows and Proxmox parts run when their machines exist. Until all three have passed, the gateway and the backend interface are provisional and no release is declared stable.

## Considered options

- **Wait for all three machines** before any implementation. Rejected: an open-ended wait on hardware.
- **Proceed on documentation.** Rejected: the unverified assumptions would surface only when the later adapters are written.

## Consequences

- If a check on WSL Containers or Proxmox fails, 0001 reopens and the network layer of the Linux slice may need rework. The backend interface asks for one narrow network capability so that a replacement touches one place.
- Linux tests run on hosted runners for every pull request. Windows and Proxmox tests run on project-owned machines for trusted branches only, never for pull requests from forks, because a self-hosted runner executes whatever a pull request contains.
- The phase 1 success criteria that name all backends cannot be met until both machines exist; they need an owner and a date.
