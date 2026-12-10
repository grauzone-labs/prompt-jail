//go:build linux && !android && (amd64 || arm64)

// Command prompt-jail-helper is the first process in the agent container of
// a sandbox: it supervises the services that definitions declare, cleans up
// processes that have ended, passes signals on and serves the management
// endpoint.
//
// It is built for Linux on amd64 and arm64.
package main

import (
	"os"

	"github.com/grauzone-labs/prompt-jail/internal/helper"
)

func main() {
	os.Exit(helper.Main(os.Args[1:], os.Stdout, os.Stderr))
}
