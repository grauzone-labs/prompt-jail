---
status: accepted
---

# Definitions are declarative YAML with typed steps

Definitions are the unit of trust: they are signed, run in a build container with declared hosts, open hosts at runtime and declare services. A definition is declarative YAML with typed steps: distribution packages with pinned versions, a download with a checksum, an npm or pip install with a lockfile, files, services, build-time hosts and runtime hosts. A free-form `run` step exists as an escape hatch and is shown prominently in previews. The toolkit can then show exactly what will be installed, derive the build-time allow-list and check that every download has a checksum.

## Considered options

- **A shell script plus a metadata file.** Rejected: a script can only be shown as text and trusted as a whole.
- **Containerfile fragments.** Rejected: they only work for OCI images, and Proxmox needs the same steps for an LXC template.

## Consequences

- The schema is a public interface that team modules depend on and is versioned from the first release.
- Unusual installers lean on the `run` step, which weakens the preview for the definitions that deserve the closest look.
