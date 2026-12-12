//go:build !unix || aix

package main

import "os"

// These targets lack unix.Flock. Operators must give each gateway its own file.
func lockAuditFile(*os.File) error { return nil }
