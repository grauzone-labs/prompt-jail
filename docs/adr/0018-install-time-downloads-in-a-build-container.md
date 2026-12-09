---
status: accepted
---

# Install-time downloads run in a throwaway build container

Module builds, agent and tool installs and updates need the network while the sandbox's own network stays closed, and most agents are npm or pip packages with dependency trees. These steps run in a throwaway build container on the backend, started from the sandbox's own image behind its own gateway, which allows only the hosts the definition declares. Modules are built into the image there; agents and tools are installed into a self-contained directory, verified and copied into the running sandbox. The sandbox's allow-list never changes for an install.

## Considered options

- **The CLI downloads on the workstation** and copies the package in. Rejected: it only works for single files or fully bundled packages.
- **Open the sandbox's allow-list temporarily.** Rejected: a manipulated agent already running there can use the registry as a way out during the install.

## Consequences

- Agents and tools must install cleanly into a self-contained directory.
- Verification is a lockfile with checksums for the whole dependency tree, which has to be maintained per version.
- On Proxmox the server needs outbound access to the registries, and the token needs rights to create and delete temporary containers.
