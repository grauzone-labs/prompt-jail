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
//   - DNS. The gateway answers every query from the allow-list alone. A host
//     name on the list resolves to the gateway's own addresses, so that the
//     client's connection arrives at the gateway. Every other name does not
//     exist. The gateway asks no other server in either case: it passes no
//     query on to the outside. It has no HTTPS or SVCB records, so it
//     advertises no Encrypted Client Hello (ECH) configuration.
//   - TLS. The gateway reads the first message of a handshake, which the
//     client sends in the clear, takes the host name from it (SNI) and, if
//     the allow-list holds that host, connects to port 443 of it and passes
//     every byte on unchanged, the first message included. It refuses a
//     handshake that names another host, names none, or includes the
//     encrypted_client_hello extension.
//   - Plain HTTP. The gateway reads the head of the first request, takes the
//     host from its Host header and, if the allow-list holds that host,
//     connects to port 80 of it and passes every byte on unchanged.
//
// This package never terminates TLS. It holds no key and no certificate, and
// takes no part in a handshake. It sends only the unencrypted alert with
// which it refuses a name. This package is built without a TLS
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
// It does not keep an allowed name from resolving to a private
// address. Keeping the workstation and other sandboxes out of reach, and
// keeping an answer to a DNS query with a forged sender inside the sandbox,
// is the task of the network that a backend builds around the gateway.
// ADR 0002's guarantee that DNS cannot carry data out depends on that
// network blocking forged senders.
//
// The forwarding services refuse protocols other than named TLS and plain
// HTTP. DNS answers come from the allow-list alone.
//
// The DNS and forwarding services do not yet emit runtime audit events.
// The credential broker lives in the credentialbroker package. It runs on
// a dedicated Git endpoint and opens its own HTTPS connections to configured
// providers, without changing how this package forwards TLS.
//
// # Limits
//
// Everything a client sends is untrusted. Before it has decided, the gateway
// reads a bounded number of bytes from a connection and gives the client a
// bounded time to name its host; a client that exceeds either loses its
// connection. Each service handles a bounded number of connections at a
// time, and further ones wait their turn. The type limits holds the
// numbers.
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
// Start runs a gateway from a Config and returns it; Close stops it.
// The AllowList controls forwarding. GitHosts controls which hosts the
// credential broker may reach on port 443. The broker owns the HTTPS
// connections. Both lists are fixed at startup.
//
// # Changing this package
//
//   - Each kind of connection the gateway forwards has a protocol value.
//     Its readBeginning function reads the named host and supplies a
//     refusal writer, including for a malformed beginning. tls.go and
//     http.go each hold one protocol value.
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
