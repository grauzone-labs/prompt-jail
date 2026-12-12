---
status: accepted
---

# All inbound access terminates at the gateway

The concept placed the token-gated reverse proxy, the user-facing SSH server's published port and Tailscale inside the container the agent controls. We move all three to the gateway: it owns the sandbox's one published port and the reverse proxy, relays user-facing SSH to the agent container, and runs Tailscale as an embedded library. The agent container publishes nothing. An agent can then neither read the access token nor tamper with the check, and Tailscale's own traffic never appears on the sandbox's allow-list, so the tailnet cannot become a way around it.

## Considered options

- **Keep all three in the agent container.** Rejected: the token and its check sit within the agent's reach, and Tailscale's control and relay hosts would have to be on the allow-list.
- **Split:** reverse proxy and SSH relay in the gateway, Tailscale in the agent container. Rejected: it keeps the allow-list conflict.

## Consequences

- The gateway is the whole trusted core: DNS, egress forwarding, credential broker, reverse proxy, SSH relay, Tailscale and audit. A flaw there affects everything.
- Adding a tool with a web interface later is a route change in the gateway, not a new published port.
- Network mode `none` keeps the shared inbound listener closed at startup and on reload. In `allowlist` and `full`, the listener uses a separate address and port from egress. Neither the access listener nor the agent container can use a reserved workstation service address. [ADR 0010](./0010-audit-log-from-two-sources.md#inbound-access) distinguishes inbound connections from outbound audit events.
- User-facing SSH shares the published port through HTTP CONNECT to the fixed authority `prompt-jail-ssh:22`. Clients use Basic credentials in `Proxy-Authorization` and receive a `407` challenge when credentials are missing or invalid. OpenSSH needs a `ProxyCommand` client for this tunnel. [User-facing SSH commands (#32)](https://github.com/grauzone-labs/prompt-jail/issues/32)
- The gateway constrains tool pages' resource loads and form submissions with Content Security Policy. Browser navigation still uses the workstation's network, outside the sandbox's allow-list. WebRTC and DNS prefetch can also use that network in browsers that ignore the gateway's controls for those features.

## Browser state on tool origins

A [service worker](https://www.w3.org/TR/service-workers/) can persist after the gateway stops and answer later navigations without contacting it. Such a response bypasses both authentication and the gateway's Content Security Policy. Closing connections or sending `Clear-Site-Data` on a later response cannot reliably retire a registration if the browser never contacts the gateway again.

The gateway prevents new registrations. It refuses service worker script requests identified by either the `Service-Worker` header or the `serviceworker` fetch destination. Its policy also restricts workers to blob URLs. [Registration requires an HTTP or HTTPS script URL](https://developer.mozilla.org/en-US/docs/Web/API/ServiceWorkerContainer/register#exceptions). The `worker-src blob:` directive allows dedicated and shared workers from blob URLs. It excludes both `data:` workers and workers loaded over HTTP or HTTPS, including same-origin scripts such as `new Worker('/worker.js')`. The gateway still allows ordinary same-origin page scripts and WebSockets. Existing registrations require browser cleanup or a fresh host name.

The access handler also serves errors on the tool's origin, including when a tool fails to respond. These documents have their own [sandbox policy](https://developer.mozilla.org/en-US/docs/Web/HTTP/Reference/Headers/Content-Security-Policy/sandbox) that blocks scripts, resource loads, forms and framing. This policy covers errors written by the access handler. Go's HTTP server can reject a request before the handler runs. For example, its 431 response for oversized request headers has no gateway Content Security Policy.

Changing a route's target would expose the old tool's browser state to another service. Rotating the gateway token does not remove session cookies, and [cookies can span ports](https://www.rfc-editor.org/rfc/rfc6265#section-8.5). For the life of a gateway process, each normalized tool host name stays bound to its first agent container address and port. A rejected update leaves both the policy and the bindings intact. Holding up to 4096 bindings without eviction bounds memory while retaining removed names across reloads and listener restarts.

The gateway cannot detect another service taking over the same address and port. The CLI and backend must allocate fresh names for such replacements and prevent reuse across sandboxes. After a gateway process restarts, a name may be reused only for the same service in the same sandbox. That allocation must account for cookies scoped to a shared parent domain and browser state left by earlier tools.
