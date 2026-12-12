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
- Network mode `none` keeps both the workstation listener and the tailnet listener closed at startup and on reload. In `allowlist` and `full`, both use a separate address and port from egress. Neither the workstation listener nor the agent container can use a reserved workstation service address. [ADR 0010](./0010-audit-log-from-two-sources.md#inbound-access) distinguishes inbound connections from outbound audit events.
- User-facing SSH shares the published port through HTTP CONNECT to the fixed authority `prompt-jail-ssh:22`. Clients use Basic credentials in `Proxy-Authorization` and receive a `407` challenge when credentials are missing or invalid. OpenSSH needs a `ProxyCommand` client for this tunnel. [User-facing SSH commands (#32)](https://github.com/grauzone-labs/prompt-jail/issues/32)
- The gateway constrains tool pages' resource loads and form submissions with Content Security Policy. Browser navigation still uses the workstation's network, outside the sandbox's allow-list. WebRTC and DNS prefetch can also use that network in browsers that ignore the gateway's controls for those features.

## Browser state on tool origins

A [service worker](https://www.w3.org/TR/service-workers/) can persist after the gateway stops and answer later navigations without contacting it. Such a response bypasses both authentication and the gateway's Content Security Policy. Closing connections or sending `Clear-Site-Data` on a later response cannot reliably retire a registration if the browser never contacts the gateway again.

The gateway prevents new registrations. It refuses service worker script requests identified by either the `Service-Worker` header or the `serviceworker` fetch destination. Its policy also restricts workers to blob URLs. [Registration requires an HTTP or HTTPS script URL](https://developer.mozilla.org/en-US/docs/Web/API/ServiceWorkerContainer/register#exceptions). The `worker-src blob:` directive allows dedicated and shared workers from blob URLs. It excludes both `data:` workers and workers loaded over HTTP or HTTPS, including same-origin scripts such as `new Worker('/worker.js')`. The gateway still allows ordinary same-origin page scripts and WebSockets. Existing registrations require browser cleanup or a fresh host name.

The access handler also serves errors on the tool's origin, including when a tool fails to respond. These documents have their own [sandbox policy](https://developer.mozilla.org/en-US/docs/Web/HTTP/Reference/Headers/Content-Security-Policy/sandbox) that blocks scripts, resource loads, forms and framing. This policy covers errors written by the access handler. Go's HTTP server can reject a request before the handler runs. For example, its 431 response for oversized request headers has no gateway Content Security Policy.

Changing a route's target would expose the old tool's browser state to another service. Rotating the access token does not remove session cookies, and [cookies can span ports](https://www.rfc-editor.org/rfc/rfc6265#section-8.5). For the life of a gateway process, each normalized tool host name stays bound to its first agent container address and port. A rejected update leaves both the policy and the bindings intact. Holding up to 4096 bindings without eviction bounds memory while retaining removed names across reloads and listener restarts.

The gateway cannot detect another service taking over the same address and port. The CLI and backend must allocate fresh names for such replacements and prevent reuse across sandboxes. After a gateway process restarts, a name may be reused only for the same service in the same sandbox. That allocation must account for cookies scoped to a shared parent domain and browser state left by earlier tools.

## Tailscale access (issue #13)

The Linux gateway embeds [tsnet](https://pkg.go.dev/tailscale.com/tsnet) and uses its private TCP listener. The gateway uses Tailscale's own coordination service. Self-hosted coordination servers are unsupported. The node stays in userspace and never advertises routes, uses an exit node or enables Funnel. It accepts access requests on the same port number as the workstation listener. Both listeners share the access policy, tool name bindings and connection revocation. Each has a separate connection limit. Only the authenticated reverse proxy and user-facing SSH relay open fresh connections to the agent container. The tailnet supplies no dialer to egress.

[ADR 0005](./0005-gateway-is-one-stateless-go-binary.md) requires one stateless gateway binary. Build that binary with `ts_omit_logtail,ts_omit_portmapper` to exclude tsnet's file-backed diagnostic logging and automatic router port mapping. A build missing either tag refuses enrollment. The gateway reads the Tailscale auth key from a pipe, gives the ephemeral node an in-memory store and provides a private directory on tmpfs for tsnet's required working directory. Keep the gateway's IPC namespace and tmpfs private from the agent container. Closing the node removes that directory. The gateway does not lock memory pages. The machine running the gateway can swap process memory and tmpfs pages to disk. Its crash dump settings also apply. A fresh process needs a new Tailscale auth key.

Each process attempts enrollment once, after its first valid access configuration opens the workstation listener. If that listener stops, the gateway closes both listeners and discards the node. A reload can reopen the workstation listener. Restoring Tailscale requires a restart with a fresh key. A network failure can leave Tailscale access unavailable until restart. The gateway cannot know whether the coordination service already consumed a single-use key after a connection failure, so it never retries with that key.

Tailscale still exchanges authenticated transport packets and implements its own peer API and control-to-node requests. These are part of the trusted embedded library. They give the agent container no network interface. Public application access and access through an exit node remain disabled.

Tailscale binds its encrypted UDP transport on all gateway interfaces, including the one facing the agent container. It can share local interface addresses as connection candidates with the coordination service and peers. Sending packets to that socket does not grant tailnet membership. The transport authenticates packets before accepting them. Keep the agent container's network isolated and non-routable as required by [ADR 0001](./0001-per-sandbox-gateway-as-enforcement-point.md). The backend controls the gateway's environment. Keep it separate from the agent container's environment. Tailscale environment settings can change library behaviour and proxy settings can affect control and relay traffic.

Shutdown cancels any enrollment in progress and closes the shared access server before waiting for node cleanup. Enrollment has a one-minute context deadline. During a reload or listener failure, the gateway closes access without waiting for node cleanup. Only process shutdown waits for cleanup, for at most six seconds. If the library stalls, cleanup can finish in the background or be cut short by process exit. The temporary directory can then remain on tmpfs until the backend removes it.

### Upgrading tsnet

Before changing the pinned Tailscale version, check these behaviours in the new dependency and repeat the hands-on tests below.

- The userspace stack enables `ProcessSubnets`. Verify that the inbound IPv4 and IPv6 filters still reject destinations outside the node's own addresses when it advertises no routes.
- Verify that tsnet still drops unmatched TCP and UDP flows without forwarding them to the gateway's loopback interface. The gateway installs no fallback handler.
- Run the tagged gateway tests to check the private listener settings, memory store, logging and port mapping. `TestTailnetOnlyServesRegisteredPorts` starts the embedded library with a fake coordination service and loopback relay. It checks the running node's route settings, packet filter and TCP and UDP handlers for both address families. A second node sends TCP and UDP traffic to unserved ports and a simulated internal address. Only the registered access port should be reachable.

### Hands-on checks still required

For each backend in [ADR 0023](./0023-hands-on-network-check-gates-any-stable-release.md), use a test tailnet and a sandbox with one tool route. Confirm that the backend delivers standard input to the gateway through a pipe. A socket or terminal cannot supply the Tailscale auth key. Confirm that a permitted peer reaches the authenticated tool and that user-facing SSH works only while enabled. Check that the services remain inaccessible from outside the tailnet and workstation.

From a permitted test peer, check that the gateway cannot route traffic to the agent container's address or to the gateway's own internal addresses. Check that unserved ports do not forward to the gateway's loopback interface.

From inside the agent container, verify that no tailnet interface or route appears and that connections to a known listening test peer fail over both IPv4 and IPv6, including through explicit grants. Observe the internal network during the check. Only the gateway's new connections to the configured tool and SSH service should carry application traffic from the peer. Repeat the isolation probes with Tailscale access disabled, including on a workstation that has its own Tailscale connection. In this case the backend must keep the workstation's routes out of the sandbox. Keep the isolation criterion open until these checks pass.
