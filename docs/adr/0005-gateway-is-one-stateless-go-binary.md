---
status: accepted
---

# The gateway is one stateless Go binary from this repository

The gateway must run as an OCI container on Podman and WSL Containers and as an LXC container on Proxmox, and it is the most security-critical part of the system. We build it as a single static Go binary in this repository, released together with the CLI, in a minimal signed image with nothing else in it. It keeps no state except the audit volume, so an update replaces the gateway container at the next `start` and brokered secrets are handed over again.

## Considered options

- **Assemble it from existing components** (a DNS server, HAProxy or Envoy, OpenSSH, the Tailscale daemon). Rejected: every component brings its own update stream and configuration language, and the image needs a shell and a package manager.
- **Own binary plus stock OpenSSH and Tailscale daemon.** Rejected: the same cost for two of the parts.

## Consequences

- The project owns security-critical network code and must give it focused review and its own tests.
- The CLI and the gateway cannot drift apart in version.
- Replacing the gateway briefly drops the agent's connections.

## Linux gateway build (issue #13)

Build the Linux release gateway with `CGO_ENABLED=0` and `-tags ts_omit_logtail,ts_omit_portmapper`. This is the single gateway binary shipped alongside the CLI. The tags remove Tailscale's file-backed diagnostics, log uploads and automatic router port mapping. The same binary runs with Tailscale off by default. Untagged development builds can still run egress and the workstation listener, but refuse Tailscale enrollment. See [ADR 0004](./0004-all-inbound-access-terminates-at-the-gateway.md#tailscale-access-issue-13) for the in-memory node and its lifetime.

Embedding the userspace network stack increases the size of the Linux gateway. With Go 1.27.5 on linux/amd64, the unstripped executable grew from about 12 MB to 33 MB. The release build keeps this code in the gateway so the image still needs no separate networking process.
