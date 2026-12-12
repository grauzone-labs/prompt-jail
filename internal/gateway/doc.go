// Package gateway is the part of a sandbox's gateway that controls what an
// agent may reach on the network: it answers the DNS queries of the agent
// container and forwards its connections by host name (ADR 0001, ADR 0002).
// The program prompt-jail-gateway runs it.
//
// # Words
//
// A client, in this package, is a program in the agent container that sends
// the gateway a DNS query or opens a connection to it. A host is a machine
// outside the sandbox that a client wants to reach, known by its host name.
// The beginning of a connection is what a client sends first: the bytes in
// which it names its host.
// A backend is the technology that runs a sandbox and sets up its networks.
// See CONTEXT.md for the project's glossary.
//
// # What it does
//
// The agent container sits on an internal network without a route out. The
// gateway is its only network peer: the only resolver it has, and the only
// machine it can connect to.
//
//   - DNS. Permitted names resolve to the gateway's own addresses, so that
//     the client's connection arrives at the gateway. For other names the
//     gateway answers NXDOMAIN. It answers client queries locally and has
//     no HTTPS or SVCB records advertising Encrypted Client Hello (ECH).
//   - TLS. The gateway reads the first message of a handshake, which the
//     client sends in the clear, takes the host name from it (SNI) and, if
//     the network mode permits that host, connects to its port 443 and passes
//     every byte on unchanged, the first message included. It refuses a
//     handshake that names another host, names none, or includes the
//     encrypted_client_hello extension.
//   - Plain HTTP. The gateway reads the head of the first request, takes the
//     host from its Host header and, if the network mode permits that host,
//     connects to port 80 of it and passes every byte on unchanged.
//   - Dedicated TCP ports. Each port forwards to the configured host and
//     port. Workstation services use a fixed numeric destination and are
//     available under <name>.workstation.internal on their configured port.
//     The destination of a dedicated listener is fixed at startup, and
//     ECH does not affect it.
//
// Egress serves DNS, named TLS, plain HTTP and dedicated TCP ports.
// The separate access package handles inbound connections from the workstation.
//
// The allowlist mode permits HTTP and TLS to listed names. Full mode
// also permits unlisted names that resolve to public addresses and
// requires an audit writer. Both modes allow dedicated TCP ports. None
// mode refuses all outbound access.
//
// The gateway never terminates TLS. It holds no key and no certificate, and
// takes no part in a handshake: all it ever sends in TLS is the unencrypted
// alert with which it refuses a name. This package is built without a TLS
// implementation, and a test checks that. A client's encrypted traffic
// stays unreadable to it.
//
// # What it does not do
//
// The allow-list holds host names, and the gateway decides once for each
// connection, by the name the connection begins with. It does not look at
// what follows. A later request on the same connection, or the encrypted
// request inside a TLS session, can ask the reached host for another host's
// content. On a host that serves many names, such as a content-delivery
// network, that stays possible (ADR 0002).
//
// ECH can hide the host name the client wants. The gateway closes a TLS
// connection if its first ClientHello carries that extension, including
// the inner form and the look-alike some clients send even without an
// encrypted name (GREASE ECH). The gateway cannot reliably tell real ECH
// from GREASE in that first message (RFC 9849, section 6.2.1). On Linux,
// set Chrome's EncryptedClientHelloEnabled policy to false in a JSON file
// in its managed policy directory, or use a client that sends neither ECH
// nor GREASE ECH. The README lists the policy directories.
//
// The gateway reaches an allowed host at whatever address its name resolves
// to, except the few kinds of address that outsideAddress refuses and the
// machine's interface addresses. It reads those addresses before each dial
// and again before relaying bytes. It skips destinations it finds on an
// interface and stops trying if it cannot read the interface addresses.
// Configured workstation addresses are accessible through their dedicated
// listeners only. Explicit allow-list entries and TCP forwards may resolve
// to private addresses. The backend network isolates the workstation and
// other sandboxes and blocks forged DNS sender addresses. The gateway
// answers client DNS queries locally. Full mode can send names from
// permitted connection attempts to the upstream resolver (ADR 0002).
//
// When given a writer for audit events, the gateway records the permitted
// name before attempting the connection. Audit write errors stop it.
// Collection on the workstation and auditing refused names are separate
// work in issue #14.
//
// # Limits
//
// Everything a client sends is untrusted. Before it has decided, the gateway
// reads a bounded number of bytes from a connection and gives the client a
// bounded time to name its host. A client that exceeds either loses its
// connection. HTTP, TLS and DNS over TCP each have a connection limit.
// All TCP forwards and workstation services share one connection limit.
// Further connections wait their turn. The type limits holds the numbers.
//
// A connection that the gateway forwards may stay open and idle for as long
// as its two ends keep it. The programs of one agent container can
// therefore take all places of their own gateway, and of no other: every
// sandbox has a gateway of its own.
//
// An error in the gateway's own code, a panic, stops the whole gateway
// rather than leaving one behind that half works: it then forwards nothing.
//
// # Use
//
// Start runs a gateway from a Config and returns it; Close stops it. The
// gateway reads its network mode and allowed names and ports at startup.
//
// # Changing this package
//
//   - HTTP and TLS forwarding each use a protocol value.
//     Its readBeginning function reads the named host and supplies a
//     refusal writer, including for a malformed beginning. tls.go and
//     http.go each hold one protocol value.
//   - outboundAccess in network_mode.go decides which names and destinations
//     the network mode and configured openings permit. Dedicated ports
//     record the outbound audit event before dialing through reach or
//     reachWorkstation.
//   - Looking up a name and opening a connection happen in outbound.go and
//     nowhere else; a test fails for another file that does either.
//   - Tests exercise the listeners over loopback or call gateway methods
//     and parsers directly with controlled inputs. The "outside" fixture
//     plays the resolver and the network and records the gateway's lookups
//     and connection attempts.
//   - Every limit has a test that fails when the limit is removed. A new
//     limit needs one too: send what exceeds it, keep the connection open,
//     and expect the gateway to close it.
//   - The three fuzz tests in fuzz_test.go cover the functions that read
//     what a client sends. Run them after a change to one of those.
package gateway
