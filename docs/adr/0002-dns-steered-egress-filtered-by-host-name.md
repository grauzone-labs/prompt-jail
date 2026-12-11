---
status: accepted
---

# Egress is steered by DNS through the gateway and filtered by host name, without opening TLS

Traffic from the agent container has to reach the gateway, and the gateway has to decide what may leave. The gateway is the agent container's only DNS resolver: for an allowed name it answers with its own address and forwards the connection to the host named in the TLS handshake or the HTTP `Host` header; for every other name it answers negatively and looks nothing up. It never intercepts TLS and installs no certificate in a sandbox. This needs no proxy settings, closes DNS as a way to carry data out, and keeps the gateway from reading model traffic.

## Considered options

- **Intercept all TLS** with a per-sandbox certificate authority. Rejected: the gateway would hold a certificate authority the sandbox trusts and read prompts; certificate pinning and per-runtime trust stores would break.
- **Intercept only brokered hosts.** Rejected for phase 1 for the same trust-store cost; an explicit broker endpoint gives the credential broker the full Git address without interception.
- **Explicit proxy variables** in the agent container. Rejected: programs that ignore them fail, and several agents run on Node, where honouring them is not the default.
- **Routing with rules by IP address.** Rejected: an internal Podman network gives the container no default route, and address sets are imprecise for hosts behind shared content-delivery networks.

## Consequences

- Only TLS with a named host and plain HTTP pass. Git works over HTTPS through the credential broker only; any other protocol needs an explicit `host:port` entry mapped to a dedicated gateway port.
- The gateway refuses TLS connections whose first message carries the Encrypted Client Hello (ECH) extension, including the look-alike GREASE ECH some clients send. Its DNS answers contain no ECH configuration.
- Allow-lists are per host name, not per path. A request to an allowed host on a shared content-delivery network can carry a different inner host; that stays possible.
- The audit log has host names for general traffic and full addresses only for brokered Git.
- The three network modes `allowlist`, `none` and `full` all stay behind the gateway. `none` blocks outbound access, including declared hosts, user-added entries, TCP forwards and workstation services. `full` keeps logging and continues to enforce protocol and destination limits.
- In `full`, DNS for an unlisted name could point to a workstation or another sandbox. Unlisted names can reach public addresses, while private addresses and well-known IPv6 transition ranges require an allow-list entry or a dedicated TCP forward. The backend supplies network isolation for the workstation and other sandboxes.
- A workstation service is allowed by name and one port. The gateway presents it under a fixed internal name and forwards that port only. An explicit service may use a fixed IPv4 link-local workstation mapping supplied by the backend. Name-based forwarding continues to refuse link-local addresses.
