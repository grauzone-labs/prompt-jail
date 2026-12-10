//go:build linux && !android && (amd64 || arm64)

package helper

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"golang.org/x/crypto/ssh"
)

// The management endpoint is an SSH server with one purpose. It accepts one
// key, the sandbox's management key, and nothing else: no password, no
// other key, no connection without authentication. To a connection that
// proved the key it answers requests about services. For a connection it
// runs no command and no shell, and it forwards no connections.
//
// Processes inside the agent container can reach the endpoint: it listens
// on an address of the container. They do not hold the management key, so
// all they can do is fail to authenticate. The limits below keep such
// attempts from using up the memory and the open files of the helper.
//
// The limits do not keep the endpoint reachable. A process that opens
// connections faster than they time out can hold every place at which a
// connection proves the key, and prompt-jail is then turned away until it
// stops. Such a process gains nothing but that; the sandbox can still be
// stopped and deleted, which does not go through the endpoint.

const (
	// handshakeTimeout is how long a connection may take to prove the
	// management key.
	handshakeTimeout = 10 * time.Second
	// maxHandshakes is how many connections may be proving the key at the
	// same time. A further connection is closed at once.
	maxHandshakes = 8
	// maxAuthTries is how many failed attempts to authenticate a connection
	// has. A client that holds the management key needs none.
	maxAuthTries = 3
)

// endpoint is the management endpoint of the helper.
type endpoint struct {
	config *ssh.ServerConfig
	// hostKey is the key with which the endpoint proves who it is.
	hostKey ssh.PublicKey
	// carryOut carries out one request and returns the answer.
	carryOut func(request string) answer
	log      func(format string, args ...any)
	// handshakes holds one entry per connection that is proving the key.
	handshakes chan struct{}
}

// newEndpoint returns an endpoint that accepts the management key and
// answers requests with carryOut.
func newEndpoint(managementKey ssh.PublicKey, carryOut func(request string) answer, log func(format string, args ...any)) (*endpoint, error) {
	// The host key is made anew at every start and kept in memory only.
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("host key: %w", err)
	}
	hostKey, err := ssh.NewSignerFromKey(private)
	if err != nil {
		return nil, fmt.Errorf("host key: %w", err)
	}
	accepted := managementKey.Marshal()
	config := &ssh.ServerConfig{
		MaxAuthTries:  maxAuthTries,
		ServerVersion: "SSH-2.0-prompt-jail-helper",
		// A management key is an Ed25519 key, so no other kind of
		// signature is accepted, the outdated ones least of all.
		PublicKeyAuthAlgorithms: []string{ssh.KeyAlgoED25519},
		// The one client of the endpoint is prompt-jail, built from this
		// repository. So the endpoint offers a few current ways to agree on
		// keys and to encrypt, and none of the older ones that the library
		// would offer for the sake of old clients. Each of the ciphers
		// protects the data against changes itself; the MACs, which do that
		// for other ciphers, are named only so that none is left to the
		// library's choice.
		Config: ssh.Config{
			KeyExchanges: []string{ssh.KeyExchangeMLKEM768X25519, ssh.KeyExchangeCurve25519},
			Ciphers:      []string{ssh.CipherChaCha20Poly1305, ssh.CipherAES256GCM, ssh.CipherAES128GCM},
			MACs:         []string{ssh.HMACSHA256ETM, ssh.HMACSHA512ETM},
		},
		// The only way to authenticate that is switched on. The library
		// calls this for a key that a client offers, and lets the client in
		// only after it has proved to hold the private half of that key.
		PublicKeyCallback: func(_ ssh.ConnMetadata, offered ssh.PublicKey) (*ssh.Permissions, error) {
			// The comparison covers the type of the key as well, so a
			// certificate for the management key is another key.
			if !bytes.Equal(offered.Marshal(), accepted) {
				return nil, errors.New("not the management key")
			}
			return &ssh.Permissions{}, nil
		},
	}
	config.AddHostKey(hostKey)
	return &endpoint{
		config:     config,
		hostKey:    hostKey.PublicKey(),
		carryOut:   carryOut,
		log:        log,
		handshakes: make(chan struct{}, maxHandshakes),
	}, nil
}

// serve accepts connections until the listener is closed.
func (e *endpoint) serve(listener net.Listener) {
	for {
		conn, err := listener.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			// For example too many open files. Wait instead of spinning.
			time.Sleep(100 * time.Millisecond)
			continue
		}
		select {
		case e.handshakes <- struct{}{}:
			go e.serveConnection(conn)
		default:
			conn.Close()
		}
	}
}

// serveConnection lets a connection prove the management key and then
// answers its requests.
func (e *endpoint) serveConnection(conn net.Conn) {
	defer conn.Close()
	defer e.surviveBug("a connection")
	authenticated, channels, requests, err := e.authenticate(conn)
	if err != nil {
		return
	}
	defer authenticated.Close()

	// Requests that concern the whole connection ask the server to listen
	// for connections to forward. The endpoint refuses them all.
	go ssh.DiscardRequests(requests)
	for opened := range channels {
		// A session is the channel on which a client sends a request.
		// Every other kind of channel asks the server to open a connection
		// on the client's behalf.
		if opened.ChannelType() != "session" {
			opened.Reject(ssh.UnknownChannelType, "the management endpoint offers sessions only")
			continue
		}
		session, sessionRequests, err := opened.Accept()
		if err != nil {
			continue
		}
		go e.serveSession(session, sessionRequests)
	}
}

// authenticate lets a connection prove the management key. The connection
// holds one of the handshakes until it has proved the key or failed to.
func (e *endpoint) authenticate(conn net.Conn) (*ssh.ServerConn, <-chan ssh.NewChannel, <-chan *ssh.Request, error) {
	defer func() { <-e.handshakes }()
	conn.SetDeadline(time.Now().Add(handshakeTimeout))
	authenticated, channels, requests, err := ssh.NewServerConn(conn, e.config)
	if err != nil {
		return nil, nil, nil, err
	}
	// The zero time takes the time limit off again: a connection that
	// proved the key may stay as long as it likes.
	conn.SetDeadline(time.Time{})
	return authenticated, channels, requests, nil
}

// surviveBug keeps a bug that shows while one connection is served from
// ending the helper, and the agent container with it: without it, a panic
// in any goroutine ends the whole program. The connection is dropped and
// the helper goes on. A function that serves a connection defers it.
func (e *endpoint) surviveBug(serving string) {
	if cause := recover(); cause != nil {
		e.log("internal error while serving %s of the management endpoint: %v. This is a bug in prompt-jail. Please report it at %s", serving, cause, issueTracker)
	}
}

// serveSession answers the one request of a session.
func (e *endpoint) serveSession(session ssh.Channel, requests <-chan *ssh.Request) {
	defer session.Close()
	defer e.surviveBug("a request")
	for request := range requests {
		// "exec" carries one line, which a common SSH server would run as a
		// command. Here the line is a request to the helper. Everything
		// else a session can ask for, such as a shell, a terminal or an
		// environment variable, is refused.
		var line struct{ Request string }
		if request.Type != "exec" || ssh.Unmarshal(request.Payload, &line) != nil {
			request.Reply(false, nil)
			continue
		}
		request.Reply(true, nil)
		answered := e.carryOut(line.Request)
		io.WriteString(session, answered.stdout)
		io.WriteString(session.Stderr(), answered.stderr)
		session.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{uint32(answered.exitStatus)}))
		return
	}
}

// parseManagementKey reads one public key in OpenSSH authorized_keys format.
// The file may also contain blank lines and comments, but no key options.
func parseManagementKey(content []byte) (ssh.PublicKey, error) {
	var key ssh.PublicKey
	lineNumber := 0
	for rawLine := range bytes.Lines(content) {
		lineNumber++
		line := bytes.TrimSpace(rawLine)
		if len(line) == 0 || line[0] == '#' {
			continue
		}
		if bytes.HasPrefix(line, []byte("-----BEGIN ")) && bytes.HasSuffix(line, []byte("PRIVATE KEY-----")) {
			return nil, errors.New("this is the private half of a key; give the public half, which ssh-keygen writes to the file that ends in \".pub\"")
		}
		// Parse one line at a time because the library skips invalid lines.
		// TrimSpace has removed any CRLF line ending. Reject a carriage
		// return within the line even if the library accepts it in a comment.
		parsed, _, options, _, err := ssh.ParseAuthorizedKey(line)
		if err != nil || bytes.IndexByte(line, '\r') >= 0 {
			return nil, fmt.Errorf("line %d is not an OpenSSH public key", lineNumber)
		}
		if len(options) > 0 {
			// Options limit what a key may do with a common SSH server.
			// The endpoint would not apply them, so it refuses them.
			return nil, errors.New("the key has options in front of it; give the key alone")
		}
		if key != nil {
			return nil, errors.New("more than one key; a sandbox has one management key")
		}
		key = parsed
	}
	if key == nil {
		return nil, errors.New("no public key in OpenSSH format found, such as \"ssh-ed25519 AAAA...\"")
	}
	if key.Type() != ssh.KeyAlgoED25519 {
		return nil, fmt.Errorf("the key is of the kind %q; a management key is an Ed25519 key, whose line starts with %q", key.Type(), ssh.KeyAlgoED25519)
	}
	return key, nil
}
