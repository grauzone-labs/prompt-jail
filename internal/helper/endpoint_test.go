//go:build linux && !android && (amd64 || arm64)

package helper_test

import (
	"crypto/rand"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestManagementKeyOpensTheManagementEndpoint(t *testing.T) {
	h := startHelper(t, []declaredService{service(t, "migration", "exit", "0")})
	h.waitForState(t, "migration", "exited")

	client, err := h.connect(ssh.PublicKeys(h.managementKey.signer))

	if err != nil {
		t.Fatalf("connect with the management key: %v", err)
	}
	defer client.Close()
	got := requestOver(t, client, "service list")
	want := answer{stdout: `{"services":[{"name":"migration","state":"exited","exitCode":0}]}` + "\n"}
	if got != want {
		t.Errorf("service list = %v, want %v", got, want)
	}
}

// certificate returns a way to authenticate with an SSH certificate: the
// statement of an authority that a key belongs to a user.
func certificate(t *testing.T, key, authority ssh.Signer) ssh.AuthMethod {
	t.Helper()
	cert := &ssh.Certificate{
		Key:             key.PublicKey(),
		CertType:        ssh.UserCert,
		KeyId:           "made up",
		ValidPrincipals: []string{"prompt-jail"},
		ValidBefore:     ssh.CertTimeInfinity,
	}
	if err := cert.SignCert(rand.Reader, authority); err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewCertSigner(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	return ssh.PublicKeys(signer)
}

// impostor claims a public key whose private half it does not hold: it
// signs with another key.
type impostor struct {
	public ssh.PublicKey
	signs  ssh.Signer
}

func (i impostor) PublicKey() ssh.PublicKey { return i.public }

func (i impostor) Sign(random io.Reader, data []byte) (*ssh.Signature, error) {
	return i.signs.Sign(random, data)
}

func TestManagementEndpointRefusesEveryoneWithoutTheManagementKey(t *testing.T) {
	h := startHelper(t, nil)
	other := newKeyPair(t)
	// The endpoint turns down a way to authenticate and lets the client try
	// another, or it ends the connection.
	const turnedDown, ended = "unable to authenticate", "handshake failed"
	for _, tc := range []struct {
		name string
		auth []ssh.AuthMethod
		want string
	}{
		{"no authentication", nil, turnedDown},
		{"another key", []ssh.AuthMethod{ssh.PublicKeys(other.signer)}, turnedDown},
		{"a password", []ssh.AuthMethod{ssh.Password("made-up-password")}, turnedDown},
		{"an empty password", []ssh.AuthMethod{ssh.Password("")}, turnedDown},
		{"answers to questions", []ssh.AuthMethod{ssh.KeyboardInteractive(
			func(string, string, []string, []bool) ([]string, error) { return nil, nil })}, turnedDown},
		{"the public half of the management key, signed with another key",
			[]ssh.AuthMethod{ssh.PublicKeys(impostor{public: h.managementKey.signer.PublicKey(), signs: other.signer})}, ended},
		{"another key with a certificate that the management key signed",
			[]ssh.AuthMethod{certificate(t, other.signer, h.managementKey.signer)}, turnedDown},
		{"the management key with a certificate that another key signed",
			[]ssh.AuthMethod{certificate(t, h.managementKey.signer, other.signer)}, turnedDown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, err := h.connect(tc.auth...)

			if err == nil {
				client.Close()
				t.Fatal("the management endpoint accepted the connection, want it refused")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("connect = %v, want %q", err, tc.want)
			}
		})
	}
}

// The endpoint agrees on keys and encrypts in a few current ways only. A
// client that offers nothing but an older way is turned away, also with the
// management key.
func TestManagementEndpointRefusesOutdatedWaysToEncrypt(t *testing.T) {
	h := startHelper(t, nil)
	for _, tc := range []struct {
		name  string
		offer ssh.Config
	}{
		{"key exchange with SHA-1", ssh.Config{KeyExchanges: []string{ssh.InsecureKeyExchangeDH14SHA1}}},
		{"key exchange of the 1990s", ssh.Config{KeyExchanges: []string{ssh.KeyExchangeDH14SHA256}}},
		{"cipher that needs a separate check with SHA-1", ssh.Config{Ciphers: []string{ssh.CipherAES128CTR}, MACs: []string{ssh.HMACSHA1}}},
		{"cipher in CBC mode", ssh.Config{Ciphers: []string{ssh.InsecureCipherAES128CBC}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, err := ssh.Dial("tcp", h.address, &ssh.ClientConfig{
				Config:          tc.offer,
				User:            "prompt-jail",
				Auth:            []ssh.AuthMethod{ssh.PublicKeys(h.managementKey.signer)},
				HostKeyCallback: ssh.InsecureIgnoreHostKey(), // the handshake is not to get that far
				Timeout:         patience,
			})

			if err == nil {
				client.Close()
				t.Fatal("the management endpoint accepted the connection, want it refused")
			}
			if !strings.Contains(err.Error(), "no common algorithm") {
				t.Errorf("connect = %v, want no common way to encrypt", err)
			}
		})
	}
}

// A client that holds the management key may ask about services, and that
// is all: the endpoint is no way to run a command in the agent container.
func TestManagementEndpointRunsNoCommand(t *testing.T) {
	h := startHelper(t, nil)
	for _, request := range []string{"id", "sh -c id", "service", "service restart database", "service list now", ""} {
		t.Run(request, func(t *testing.T) {
			got := h.request(t, request)

			want := answer{
				stderr: `prompt-jail-helper: request ` + quoted(request) + ` not understood: the requests are ` +
					`"service list", "service start <name>" and "service stop <name>"` + "\n",
				exitStatus: 2,
			}
			if got != want {
				t.Errorf("request %q = %v, want %v", request, got, want)
			}
		})
	}
}

// quoted returns text the way the helper quotes text that it did not
// write. No request in these tests has a character that needs an escape.
func quoted(text string) string { return `"` + text + `"` }

func TestManagementEndpointOffersNothingButRequests(t *testing.T) {
	h := startHelper(t, nil)
	client := h.connectWithManagementKey(t)
	session := func(t *testing.T) *ssh.Session {
		t.Helper()
		session, err := client.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { session.Close() })
		return session
	}

	t.Run("a shell", func(t *testing.T) {
		if err := session(t).Shell(); err == nil {
			t.Error("the endpoint started a shell, want it refused")
		}
	})
	t.Run("a terminal", func(t *testing.T) {
		if err := session(t).RequestPty("xterm", 24, 80, ssh.TerminalModes{}); err == nil {
			t.Error("the endpoint gave the session a terminal, want it refused")
		}
	})
	t.Run("an environment variable", func(t *testing.T) {
		if err := session(t).Setenv("PATH", "/tmp"); err == nil {
			t.Error("the endpoint set an environment variable, want it refused")
		}
	})
	t.Run("a subsystem, such as file transfer", func(t *testing.T) {
		if err := session(t).RequestSubsystem("sftp"); err == nil {
			t.Error("the endpoint started a subsystem, want it refused")
		}
	})
	t.Run("a connection from the agent container to somewhere else", func(t *testing.T) {
		target, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer target.Close()
		reached := make(chan struct{})
		go func() {
			if conn, err := target.Accept(); err == nil {
				conn.Close()
				close(reached)
			}
		}()

		conn, err := client.Dial("tcp", target.Addr().String())

		if err == nil {
			conn.Close()
			t.Error("the endpoint opened a connection for the client, want it refused")
		}
		select {
		case <-reached:
			t.Error("the endpoint connected to the address the client named")
		case <-time.After(100 * time.Millisecond):
		}
	})
	t.Run("a port in the agent container that leads to the client", func(t *testing.T) {
		listener, err := client.Listen("tcp", "127.0.0.1:0")

		if err == nil {
			listener.Close()
			t.Error("the endpoint listens on a port for the client, want it refused")
		}
	})
}

// Processes in the agent container can connect to the endpoint without
// holding the key. The endpoint lets only a few connections prove the key
// at the same time and closes the others at once, so that such processes
// cannot use up the helper.
func TestManagementEndpointKeepsOnlyAFewUnauthenticatedConnectionsOpen(t *testing.T) {
	h := startHelper(t, nil)
	var silent []net.Conn
	for range 50 {
		conn, err := net.Dial("tcp", h.address)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		silent = append(silent, conn)
	}

	open := 0
	for _, conn := range silent {
		// The endpoint greets a connection that it lets prove the key, and
		// then waits for it. It closes any other without a word.
		conn.SetReadDeadline(time.Now().Add(patience))
		greeting := make([]byte, len("SSH-2.0-"))
		if _, err := io.ReadFull(conn, greeting); err == nil {
			open++
		}
	}

	const most = 8
	if open == 0 || open > most {
		t.Errorf("the endpoint keeps %d of 50 silent connections open, want some, and at most %d", open, most)
	}

	for _, conn := range silent {
		conn.Close()
	}
	eventually(t, "the endpoint accepts the management key again when the silent connections are gone", func() bool {
		client, err := h.connect(ssh.PublicKeys(h.managementKey.signer))
		if err != nil {
			return false
		}
		client.Close()
		return true
	})
}

func TestConnectionThatDoesNotAuthenticateInTimeIsClosed(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the ten seconds the endpoint gives a connection")
	}
	t.Parallel()
	h := startHelper(t, nil)
	conn, err := net.Dial("tcp", h.address)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	start := time.Now()
	conn.SetReadDeadline(start.Add(30 * time.Second))

	_, err = io.Copy(io.Discard, conn)

	if err != nil {
		t.Fatalf("the endpoint kept a silent connection open for 30 seconds: %v", err)
	}
	if waited := time.Since(start); waited < 9*time.Second || waited > 20*time.Second {
		t.Errorf("the endpoint closed a silent connection after %v, want after about 10 seconds", waited)
	}
}
