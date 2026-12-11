// Package access serves inbound traffic from the workstation to the agent
// container. Its connections use an address configured by the backend and
// are separate from the gateway's DNS-steered egress.
//
// One listener serves token-gated requests to configured host names and
// carries user-facing SSH through authenticated CONNECT requests. CONNECT
// relays the SSH bytes without interpreting them. Disabling user-facing
// SSH, changing a route or rotating the token revokes affected connections.
//
// The listener serves up to 512 connections across both protocols. It
// allows 10 seconds to send a request header and 10 seconds to dial an
// upstream. Request and response headers are limited to about 64 KiB,
// including a small parsing allowance in Go's HTTP server.
//
// # Changing this package
//
// Keep access dials pinned to the agent container address from startup.
// Test changed listener and configuration limits at their boundaries.
// Run FuzzAccessRequestTarget and FuzzAccessBrowserOrigin after changing
// the corresponding request checks.
package access
