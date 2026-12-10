//go:build linux && !android && (amd64 || arm64)

package helper

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// A bug in the helper that shows while one connection is served must not
// end the helper: it is the process that keeps the agent container alive.
// No request from the outside makes the helper panic, so this test builds
// an endpoint whose requests do.
func TestBugWhileServingOneConnectionDoesNotEndTheEndpoint(t *testing.T) {
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	managementKey, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var logged []string
	management, err := newEndpoint(managementKey.PublicKey(),
		func(request string) answer {
			if request == "break" {
				panic("made-up bug")
			}
			return answer{stdout: "fine\n"}
		},
		func(format string, args ...any) {
			mu.Lock()
			defer mu.Unlock()
			logged = append(logged, format)
		})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go management.serve(listener)
	request := func(line string) (string, error) {
		address := listener.Addr().String()
		deadline := time.Now().Add(10 * time.Second)
		dialer := net.Dialer{Deadline: deadline}
		connection, err := dialer.Dial("tcp", address)
		if err != nil {
			return "", err
		}
		defer connection.Close()
		// Bound the handshake and request as well as the TCP dial.
		if err := connection.SetDeadline(deadline); err != nil {
			return "", err
		}
		conn, channels, requests, err := ssh.NewClientConn(connection, address, &ssh.ClientConfig{
			User:            "prompt-jail",
			Auth:            []ssh.AuthMethod{ssh.PublicKeys(managementKey)},
			HostKeyCallback: ssh.FixedHostKey(management.hostKey),
		})
		if err != nil {
			return "", err
		}
		client := ssh.NewClient(conn, channels, requests)
		defer client.Close()
		session, err := client.NewSession()
		if err != nil {
			return "", err
		}
		defer session.Close()
		out, err := session.Output(line)
		// SSH can report a missing exit status when the transport expires.
		if err != nil && !time.Now().Before(deadline) {
			return "", fmt.Errorf("request %q exceeded its deadline", line)
		}
		return string(out), err
	}

	_, err = request("break")

	var noAnswer *ssh.ExitMissingError
	if !errors.As(err, &noAnswer) {
		t.Errorf("the request that hit the bug = %v, want the session ended without an answer", err)
	}
	if got, err := request("anything else"); got != "fine\n" || err != nil {
		t.Errorf("the next request = %q, %v, want it answered", got, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(logged) != 1 || !strings.Contains(logged[0], "internal error while serving") {
		t.Errorf("the endpoint logged %q, want one line about the bug", logged)
	}
}
