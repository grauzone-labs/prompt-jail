// Command prompt-jail creates and manages sandboxes for AI coding agents.
//
// It is the one program of the command-line interface. Its alias pjail is a
// symbolic link to this program, not a program of its own.
package main

import (
	"os"

	"github.com/grauzone-labs/prompt-jail/internal/cli"
)

func main() {
	os.Exit(cli.Main(os.Args[1:], os.Stdout, os.Stderr))
}
