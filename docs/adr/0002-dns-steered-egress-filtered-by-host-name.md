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
- The three network modes `allowlist`, `none` and `full` all stay behind the gateway. `none` overrides declared hosts; `full` allows every host name but keeps logging, the protocol limit and the isolation from the workstation and other sandboxes.
- A workstation service is allowed by name and one port; the gateway presents it under a fixed internal name and forwards that port only.

## Gateway decisions added in issue #10

The public-address rule below narrows the Consequences statement that `full` allows every host name.

- `none` blocks outbound access through declared hosts, user-added entries, TCP forwards and workstation services.
- The gateway answers client DNS queries locally in every mode. In `full`, valid host names can be sent to the gateway's upstream resolver when the agent opens a connection. The gateway excludes loopback names and reserved aliases from those lookups. With `allowlist`, outbound lookups require an allow-list entry or TCP forward. With `none`, there are no outbound lookups.
- In `full`, DNS for an unlisted name could point to a workstation or another sandbox. The gateway narrows forwarding in `full` by limiting unlisted names to public addresses. HTTP or TLS to a non-public address, including a known IPv6 transition address, requires an allow-list entry. A TCP forward grants access on its dedicated port. The gateway also reserves the usual container runtime host and gateway aliases. Destination filtering and backend network isolation together protect the workstation and other sandboxes.
- An explicit TCP forward names its destination with a DNS host name and a port. A workstation service is configured with a numeric address and a port.
- The ECH refusal applies to the TLS listener in every mode. Dedicated TCP ports forward to a fixed destination without inspecting a TLS handshake.
- A workstation service may use a fixed IPv4 link-local address supplied by the backend. Name-based forwarding continues to refuse link-local addresses.
- Workstation address reservations take precedence over the allow-list and TCP forward grants above. HTTP and TLS forwarding and TCP forwards refuse each configured workstation address. The reservation covers an IPv4 address and its IPv4-mapped, IPv4-translated, IPv4-compatible, NAT64 (`64:ff9b::/96`) and 6to4 forms, whichever form was configured. The gateway still dials the workstation service's configured address and port. The backend network must isolate other translation prefixes.
- A workstation service uses its service port on the gateway, distinct from DNS, TLS and HTTP. When the gateway uses standard ports, it reserves 53 for DNS, 443 for TLS and 80 for HTTP.
- The gateway stops forwarding if it cannot write an outbound audit event. [ADR 0010](./0010-audit-log-from-two-sources.md#stop-on-audit-failure-and-preserve-incomplete-records) records the stderr deadline and file requirements.

## Tailnet address reservations (issue #13)

When the gateway enables Tailscale, the tailnet takes precedence over explicit grants. The gateway rejects destinations in the shared IPv4 block `100.64.0.0/10` and the Tailscale IPv6 block `fd7a:115c:a1e0::/48` even for allow-listed names, TCP forwards and workstation services. It checks the IPv4 aliases listed above as well. A network using shared IPv4 addresses for unrelated services must move those services outside this block or leave Tailscale disabled. These reservations also apply to the gateway's egress and workstation listeners and the agent container address.

The embedded node has no route in the gateway's system network stack. The address check also protects the agent container when the system has its own route to those ranges. The backend remains responsible for isolating other translation prefixes and preventing separate routes into the tailnet.
