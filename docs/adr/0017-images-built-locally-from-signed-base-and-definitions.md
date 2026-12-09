---
status: accepted
---

# Images are built locally from a signed base and signed definitions

The concept said the toolkit composes an image from selected modules and also that a sandbox is "always built from exactly the reviewed image", but a locally composed image has a digest nobody published. Only the base is published as an image. A module is a signed definition, and the toolkit runs the selected modules' steps on top of the base on the user's backend and records the resulting digest in the state store. The same steps produce an OCI image and an LXC template, and team modules use the same path.

## Considered options

- **Pre-built signed layers stacked locally.** Rejected: independent layers over one base collide in shared files such as the package database, which rules out most of the module list.
- **Pre-built signed images per combination.** Rejected: hundreds of combinations to build, sign and patch, and no place for team modules.

## Consequences

- The signature covers the base and the definitions, not the final image.
- Builds need network access, and reproducibility depends on how strictly definitions pin what they download.
- On Proxmox the template is built on the server: the signed base template is uploaded once, a temporary container is created from it, the steps run over the management channel, and the result is converted into a template of which sandboxes are copies. Building on the workstation was rejected because a Windows workstation lacks the tooling. The token permissions for converting and copying are unverified.
