---
status: accepted
---

# Ubuntu LTS is the base distribution

Typed package steps, one base for OCI images and LXC templates, and a module list that includes the Azure CLI, the .NET SDK, Playwright with browsers and an optional SQL Server need one concrete distribution. We use one Ubuntu long-term-support release for both the base image and the base LXC template, because it is the distribution on which the whole module list is supported by its vendors, and Proxmox ships and tests Ubuntu templates.

## Considered options

- **Debian stable.** Rejected: SQL Server on Linux is not supported on Debian as far as we know.
- **Alpine.** Rejected: its different C library breaks SQL Server, Playwright's browsers and several agents' prebuilt binaries.

## Consequences

- A larger base image, and the project follows one vendor's release and security process.
- Changing the base later means revisiting every definition's package steps.
- The vendor support claims were not re-checked when this was decided and must be confirmed when the modules are written.
