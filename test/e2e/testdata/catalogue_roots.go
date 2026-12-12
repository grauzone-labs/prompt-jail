// The catalogue test overlay adds this file to the CLI in its temporary
// build directory. It never changes the workstation's trusted certificates.
package main

import (
	"crypto/x509"
	"os"
)

func init() {
	roots := x509.NewCertPool()
	if path := os.Getenv("PROMPT_JAIL_TEST_CA"); path != "" {
		cert, err := os.ReadFile(path)
		if err != nil {
			panic(err)
		}
		if !roots.AppendCertsFromPEM(cert) {
			panic("invalid catalogue test certificate")
		}
	}
	x509.SetFallbackRoots(roots)
}
