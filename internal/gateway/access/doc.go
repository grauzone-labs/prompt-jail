// Package access serves inbound traffic from the workstation to the agent
// container. Its connections use an address configured by the backend and
// are separate from the gateway's DNS-steered egress.
//
// The local and optional tailnet listeners share one access policy. Both
// serve token-gated requests to configured host names and
// carry user-facing SSH through authenticated CONNECT requests. CONNECT
// relays the SSH bytes without interpreting them. Disabling user-facing
// SSH, removing a route or rotating the token revokes affected connections.
// A gateway process binds up to 4096 distinct tool host names to their
// original destinations, including names removed from the current policy.
//
// Each listener serves up to 512 connections across both protocols. It
// allows 10 seconds for request headers, 10 seconds to dial an upstream,
// and 10 seconds for the tool's response headers after sending the request.
// Request and response headers are limited to about 64 KiB,
// including a small parsing allowance in Go's HTTP server.
//
// # Changing this package
//
// Keep access dials pinned to the agent container address from startup.
// Test changed listener and configuration limits at their boundaries.
// Run FuzzAccessRequestTarget and FuzzAccessBrowserOrigin after changing
// the corresponding request checks.
package access
