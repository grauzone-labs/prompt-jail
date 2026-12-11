package gateway

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// tlsHost is a fake host outside the sandbox. It speaks TLS with a key and a
// certificate of its own, which the gateway never sees. To each line a
// client sends, it answers with a line that repeats it.
type tlsHost struct {
	name        string
	address     string
	certificate *x509.Certificate
	// connections hands the test what each connection carried, once the
	// connection has ended.
	connections chan *recording
}

func startTLSHost(t *testing.T, name string) *tlsHost {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: name},
		DNSNames:              []string{name},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })

	host := &tlsHost{name: name, address: listener.Addr().String(), certificate: certificate, connections: make(chan *recording, 16)}
	config := &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go host.serve(conn, config)
		}
	}()
	return host
}

func (h *tlsHost) serve(conn net.Conn, config *tls.Config) {
	recorded := record(conn)
	defer func() { h.connections <- recorded }()
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(patience))
	session := tls.Server(recorded, config)
	lines := bufio.NewScanner(session)
	for lines.Scan() {
		fmt.Fprintf(session, "%s heard: %s\n", h.name, lines.Text())
	}
	session.Close()
}

// next returns what the host's next finished connection carried.
func (h *tlsHost) next(t *testing.T) *recording {
	t.Helper()
	select {
	case recorded := <-h.connections:
		return recorded
	case <-time.After(patience):
		t.Fatal("no connection arrived at the host")
		return nil
	}
}

// trust returns the certificates a client accepts: that of the host alone.
func (h *tlsHost) trust() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(h.certificate)
	return pool
}

// recording is a connection that keeps every byte it carries.
type recording struct {
	net.Conn
	mu       sync.Mutex
	sent     bytes.Buffer
	received bytes.Buffer
}

func record(conn net.Conn) *recording { return &recording{Conn: conn} }

func (r *recording) Read(p []byte) (int, error) {
	n, err := r.Conn.Read(p)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.received.Write(p[:n])
	return n, err
}

func (r *recording) Write(p []byte) (int, error) {
	n, err := r.Conn.Write(p)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent.Write(p[:n])
	return n, err
}

// carried returns what the connection sent and received so far.
func (r *recording) carried() (sent, received []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return bytes.Clone(r.sent.Bytes()), bytes.Clone(r.received.Bytes())
}

// say sends a line over a TLS session and returns the line that comes back.
func say(t *testing.T, session *tls.Conn, line string) string {
	t.Helper()
	if _, err := fmt.Fprintln(session, line); err != nil {
		t.Fatal(err)
	}
	reply, err := bufio.NewReader(session).ReadString('\n')
	if err != nil {
		t.Fatalf("reply to %q: %v", line, err)
	}
	return reply
}

func TestTLSConnectionNamingAnAllowedHostReachesThatHost(t *testing.T) {
	world := &outside{}
	first, second := startTLSHost(t, "allowed.example"), startTLSHost(t, "second.example")
	world.host("allowed.example", 443, first.address)
	world.host("second.example", 443, second.address)
	g := startGateway(t, world, "allowed.example", "second.example")

	for _, host := range []*tlsHost{first, second} {
		session := tls.Client(connect(t, g, ServiceTLS), &tls.Config{ServerName: host.name, RootCAs: host.trust()})

		reply := say(t, session, "hello")

		if want := host.name + " heard: hello\n"; reply != want {
			t.Errorf("reply through the gateway = %q, want %q", reply, want)
		}
	}
	world.expectReached(t,
		"lookup allowed.example.", "connect 203.0.113.1:443",
		"lookup second.example.", "connect 203.0.113.2:443")
}

// The third acceptance criterion of issue #9: the gateway never terminates
// TLS. The handshake takes place between the client and the host: the
// client receives the certificate of the host itself, for which the gateway
// has no key, and every byte of the connection arrives at the other end as
// it was sent.
func TestGatewayNeverTerminatesTLS(t *testing.T) {
	world := &outside{}
	host := startTLSHost(t, "allowed.example")
	world.host("allowed.example", 443, host.address)
	g := startGateway(t, world, "allowed.example")
	client := record(connect(t, g, ServiceTLS))
	session := tls.Client(client, &tls.Config{ServerName: "allowed.example", RootCAs: host.trust()})

	say(t, session, "a secret")
	state := session.ConnectionState()
	// End the session from the client's side and read until the host has
	// ended it too, so that both recordings are complete.
	if err := session.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if rest, err := io.ReadAll(session); err != nil || len(rest) != 0 {
		t.Fatalf("end of the session = %q, %v, want the host to end it cleanly", rest, err)
	}
	atHost := host.next(t)

	if got := state.PeerCertificates[0]; !got.Equal(host.certificate) {
		t.Errorf("the client received the certificate of %q with serial %v, want the certificate of the host itself", got.Subject.CommonName, got.SerialNumber)
	}
	clientSent, clientReceived := client.carried()
	hostSent, hostReceived := atHost.carried()
	if len(clientSent) == 0 || !bytes.Equal(hostReceived, clientSent) {
		t.Errorf("the host received %d bytes that differ from the %d bytes the client sent", len(hostReceived), len(clientSent))
	}
	if len(hostSent) == 0 || !bytes.Equal(clientReceived, hostSent) {
		t.Errorf("the client received %d bytes that differ from the %d bytes the host sent", len(clientReceived), len(hostSent))
	}
	if bytes.Contains(hostReceived, []byte("a secret")) {
		t.Error("the line the client sent crossed the gateway unencrypted")
	}
}

// The second acceptance criterion of issue #9: a handshake naming a host
// that is not allowed is refused. The agent container reaches the gateway
// under the address of an allowed name, and names another host in the
// handshake.
func TestHandshakeNamingAHostThatIsNotAllowedIsRefused(t *testing.T) {
	for name, config := range map[string]*tls.Config{
		"another host":                {ServerName: "refused.example"},
		"a host below an allowed one": {ServerName: "www.allowed.example"},
		"a host above an allowed one": {ServerName: "example"},
		// Go's TLS client names no host when it is given an address or
		// nothing.
		"an address": {ServerName: "192.0.2.1"},
		"no host":    {InsecureSkipVerify: true},
	} {
		t.Run(name, func(t *testing.T) {
			world := &outside{}
			host := startTLSHost(t, "allowed.example")
			world.host("allowed.example", 443, host.address)
			world.host("refused.example", 443, host.address)
			g := startGateway(t, world, "allowed.example")
			config.RootCAs = host.trust()
			session := tls.Client(connect(t, g, ServiceTLS), config)

			err := session.Handshake()

			if err == nil {
				t.Fatal("the handshake succeeded, want it refused")
			}
			world.expectUntouched(t)
		})
	}
}

// The program in the agent container learns more than "connection closed":
// the gateway refuses with the alert of a server that serves no host of
// that name.
func TestRefusedHandshakeEndsWithTheAlertForAnUnknownName(t *testing.T) {
	g := startGateway(t, &outside{}, "allowed.example")
	session := tls.Client(connect(t, g, ServiceTLS), &tls.Config{ServerName: "refused.example"})

	err := session.Handshake()

	// Go reports an alert from the other side as a "remote error".
	var remote *net.OpError
	if want := "tls: unrecognized name"; !errors.As(err, &remote) || remote.Op != "remote error" || remote.Err.Error() != want {
		t.Errorf("handshake = %v, want the alert %q from the gateway", err, want)
	}
}

// The helpers below build the first message of a TLS handshake by hand, so
// that tests can send handshakes no TLS library would.

// tlsRecord wraps a payload in a TLS record of the given kind.
func tlsRecord(kind byte, payload []byte) []byte {
	header := []byte{kind, 3, 1}
	return append(binary.BigEndian.AppendUint16(header, uint16(len(payload))), payload...)
}

// handshakeMessage wraps a body in a handshake message of the given kind.
func handshakeMessage(kind byte, body []byte) []byte {
	return append([]byte{kind, byte(len(body) >> 16), byte(len(body) >> 8), byte(len(body))}, body...)
}

// helloBody returns the body of a ClientHello with the given extensions.
func helloBody(extensions ...[]byte) []byte {
	body := []byte{3, 3}                     // the version
	body = append(body, make([]byte, 32)...) // the random bytes
	body = append(body, 0)                   // no session ID
	body = append(body, 0, 2, 0x13, 0x01)    // one cipher suite
	body = append(body, 1, 0)                // one compression method: none
	all := bytes.Join(extensions, nil)
	return append(binary.BigEndian.AppendUint16(body, uint16(len(all))), all...)
}

// extension returns a ClientHello extension of the given kind.
func extension(kind uint16, content []byte) []byte {
	e := binary.BigEndian.AppendUint16(nil, kind)
	return append(binary.BigEndian.AppendUint16(e, uint16(len(content))), content...)
}

// serverNames returns the server name extension with the given entries.
func serverNames(entries ...[]byte) []byte {
	list := bytes.Join(entries, nil)
	return extension(extensionSNI, append(binary.BigEndian.AppendUint16(nil, uint16(len(list))), list...))
}

// nameEntry returns one entry of the server name extension.
func nameEntry(kind byte, name string) []byte {
	return append(binary.BigEndian.AppendUint16([]byte{kind}, uint16(len(name))), name...)
}

// hostNameEntry returns the entry that names a host.
func hostNameEntry(name string) []byte { return nameEntry(serverNameHostName, name) }

// clientHello returns a ClientHello in one record that names the host.
func clientHello(name string) []byte {
	return clientHelloWithExtensions(serverNames(hostNameEntry(name)))
}

func clientHelloWithExtensions(extensions ...[]byte) []byte {
	return tlsRecord(recordHandshake, handshakeMessage(handshakeClientHello, helloBody(extensions...)))
}

// echWireType is the RFC 9849 wire value, independent of the parser constant.
const echWireType = 0xfe0d

// echOuterExtension builds the wire shape of an ECH outer extension. Tests
// supply synthetic encapsulated-key and payload bytes.
func echOuterExtension(enc, payload []byte) []byte {
	content := []byte{0, 0, 1, 0, 1, 42} // outer, HKDF-SHA256, AES-128-GCM, config ID
	content = append(binary.BigEndian.AppendUint16(content, uint16(len(enc))), enc...)
	content = append(binary.BigEndian.AppendUint16(content, uint16(len(payload))), payload...)
	return extension(echWireType, content)
}

// greaseECHExtension gives GREASE its outer form with synthetic key and
// payload bytes.
func greaseECHExtension() []byte {
	enc := make([]byte, 32)
	enc[0] = 9 // Use the X25519 base point as a synthetic encapsulated key.
	return echOuterExtension(enc, bytes.Repeat([]byte{0xa5}, 128))
}

func TestGatewayRefusesEncryptedClientHelloForAnAllowedHost(t *testing.T) {
	names := serverNames(hostNameEntry("allowed.example"))
	outer := echOuterExtension(bytes.Repeat([]byte{0x41}, 32), bytes.Repeat([]byte{0x42}, 48))
	for _, tt := range []struct {
		name       string
		extensions [][]byte
	}{
		{"outer after the server name", [][]byte{names, outer}},
		{"GREASE before the server name", [][]byte{greaseECHExtension(), names}},
		{"inner on the incoming connection", [][]byte{names, extension(echWireType, []byte{1})}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			world := &outside{}
			world.host("allowed.example", 443, startRawHost(t).address)
			g := startGateway(t, world, "allowed.example")
			conn := connect(t, g, ServiceTLS)
			sent := clientHelloWithExtensions(tt.extensions...)
			if _, err := conn.Write(sent); err != nil {
				t.Fatal(err)
			}

			if got := untilClosed(t, conn, promptly); len(got) != 0 {
				t.Errorf("the gateway answered %x, want it to close without sending bytes", got)
			}
			world.expectUntouched(t)
		})
	}
}

func TestAllowedClientHelloWithoutECHReachesTheHostUnchanged(t *testing.T) {
	world := &outside{}
	host := startRawHost(t)
	world.host("allowed.example", 443, host.address)
	g := startGateway(t, world, "allowed.example")
	conn := connect(t, g, ServiceTLS)
	sent := clientHello("allowed.example")
	if _, err := conn.Write(sent); err != nil {
		t.Fatal(err)
	}
	finishSending(t, conn)
	if got := host.next(t); !bytes.Equal(got, sent) {
		t.Errorf("the host received %x, want the ClientHello %x unchanged", got, sent)
	}
}

// A malformed extension keeps its framing error even when ECH was offered.
func TestMalformedClientHelloExtensionsWithECHKeepTheirError(t *testing.T) {
	names := serverNames(hostNameEntry("allowed.example"))
	inner := extension(echWireType, []byte{1})
	for name, sent := range map[string][]byte{
		"truncated ECH":       clientHelloWithExtensions(names, []byte{0xfe, 0x0d, 0, 2, 1}),
		"truncated after ECH": clientHelloWithExtensions(names, inner, []byte{0, 0x2b, 0, 1}),
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := readClientHello(bytes.NewReader(sent))
			var problem *malformed
			if !errors.As(err, &problem) || problem.Error() != "has a ClientHello whose extensions do not fit it" {
				t.Errorf("ClientHello error = %v, want the extension framing error", err)
			}
		})
	}
}

// Some other extension, as every real ClientHello carries several.
var otherExtension = extension(0x002b, []byte{2, 3, 4})

// padding returns an extension that only takes up room, as real clients
// send it (RFC 7685).
func padding(size int) []byte { return extension(0x0015, make([]byte, size)) }

// largestHello returns the handshake message of the largest ClientHello the
// gateway reads: its body is exactly maxClientHello bytes long, and it names
// the host.
func largestHello(name string) []byte {
	names := serverNames(hostNameEntry(name))
	without := len(helloBody(names, padding(0)))
	return handshakeMessage(handshakeClientHello, helloBody(names, padding(maxClientHello-without)))
}

// The gateway refuses each of these at once: it does not wait for more
// bytes, and it does not wait for the client to hang up. The test keeps its
// side of the connection open, so a gateway that went on reading would be
// noticed.
func TestHandshakeTheGatewayCannotReadIsNotForwarded(t *testing.T) {
	allowed := hostNameEntry("allowed.example")
	hello := func(body []byte) []byte {
		return tlsRecord(recordHandshake, handshakeMessage(handshakeClientHello, body))
	}
	valid := helloBody(serverNames(allowed))
	oneByteRecords := func(count int) []byte {
		var records []byte
		for range count {
			records = append(records, tlsRecord(recordHandshake, []byte{0})...)
		}
		return records
	}
	for name, beginning := range map[string][]byte{
		"not TLS at all":                       []byte("hello, is anybody there?\r\n\r\n"),
		"an HTTP request":                      []byte("GET / HTTP/1.1\r\nHost: allowed.example\r\n\r\n"),
		"a record that is no handshake":        tlsRecord(23, valid),
		"a record of another protocol version": append([]byte{recordHandshake, 2, 0}, clientHello("allowed.example")[3:]...),
		"an empty record":                      tlsRecord(recordHandshake, nil),
		// The largest ClientHello the gateway reads, with its header, is
		// four bytes more than one record may hold.
		"a record larger than TLS allows":            tlsRecord(recordHandshake, largestHello("allowed.example")),
		"a handshake message that is no ClientHello": tlsRecord(recordHandshake, handshakeMessage(2, valid)),
		// Only the length is sent; the gateway must not wait for the rest.
		"a ClientHello larger than the gateway reads": tlsRecord(recordHandshake, []byte{handshakeClientHello, 0, 0x40, 0x01}),
		// A ClientHello of a size the gateway reads, cut into more records
		// than it reads: each record carries one byte and costs six.
		"a ClientHello in more records than the gateway reads": slices.Concat(
			tlsRecord(recordHandshake, []byte{handshakeClientHello, 0, 0x40, 0x00}), oneByteRecords(maxHandshakeRead/6+1)),
		"a ClientHello that ends early":                 hello(valid[:20]),
		"a ClientHello without extensions":              hello(valid[:len(valid)-len(serverNames(allowed))-2]),
		"a ClientHello without a server name":           hello(helloBody(otherExtension)),
		"a server name that is empty":                   hello(helloBody(serverNames(hostNameEntry("")))),
		"a server name extension that is empty":         hello(helloBody(extension(extensionSNI, nil))),
		"two server name extensions":                    hello(helloBody(serverNames(allowed), serverNames(allowed))),
		"two names in the server name extension":        hello(helloBody(serverNames(allowed, allowed))),
		"a name that is no host name":                   hello(helloBody(serverNames(nameEntry(1, "allowed.example")))),
		"an extension longer than the ClientHello":      hello(valid[:len(valid)-1]),
		"extensions shorter than the ClientHello":       hello(append(bytes.Clone(valid), 0)),
		"a name longer than its extension":              hello(helloBody(extension(extensionSNI, []byte{0, 5, 0, 0, 9, 'a', 'b'}))),
		"data after the ClientHello in the same record": tlsRecord(recordHandshake, append(handshakeMessage(handshakeClientHello, valid), 1, 2, 3)),
		"a host name with a byte that ends text early":  clientHello("allowed.example\x00.refused.example"),
		"a host name with a line break":                 clientHello("allowed.example\n"),
		"a host name with a port":                       clientHello("allowed.example:443"),
		"a host name with a letter outside ASCII":       clientHello("allowed.e\u212axample"),
	} {
		t.Run(name, func(t *testing.T) {
			world := &outside{}
			world.host("allowed.example", 443, startRawHost(t).address)
			limits := defaultLimits
			limits.farewell = impatient.farewell
			g := startLimitedGateway(t, world, limits, "allowed.example")
			conn := connect(t, g, ServiceTLS)

			// The gateway may hang up before all of it is written.
			_, _ = conn.Write(beginning)
			answer := untilClosed(t, conn, promptly)

			world.expectUntouched(t)
			// The gateway sends nothing of its own, or the alert that
			// refuses a name.
			refusal := []byte{recordAlert, 3, 3, 0, 2, alertFatal, alertUnrecognizedName}
			if len(answer) != 0 && !bytes.Equal(answer, refusal) {
				t.Errorf("the gateway answered %x, want nothing or the alert %x", answer, refusal)
			}
		})
	}
}

// The largest ClientHello the gateway reads does not fit one record, so it
// arrives in two, and is forwarded.
func TestLargestClientHelloIsForwarded(t *testing.T) {
	world := &outside{}
	host := startRawHost(t)
	world.host("allowed.example", 443, host.address)
	g := startGateway(t, world, "allowed.example")
	conn := connect(t, g, ServiceTLS)
	message := largestHello("allowed.example")
	sent := slices.Concat(tlsRecord(recordHandshake, message[:maxRecordSize]), tlsRecord(recordHandshake, message[maxRecordSize:]))

	if _, err := conn.Write(sent); err != nil {
		t.Fatal(err)
	}
	finishSending(t, conn)

	if got := host.next(t); !bytes.Equal(got, sent) {
		t.Errorf("the host received %d bytes, want the %d bytes of the ClientHello as sent", len(got), len(sent))
	}
}

// A ClientHello may arrive in pieces: spread over several TLS records, and
// in as many network packets as the sender likes. The host receives it
// unchanged.
func TestClientHelloInPiecesIsForwardedUnchanged(t *testing.T) {
	message := handshakeMessage(handshakeClientHello, helloBody(otherExtension, serverNames(hostNameEntry("allowed.example")), otherExtension))
	inOneRecord := tlsRecord(recordHandshake, message)
	inThreeRecords := slices.Concat(
		tlsRecord(recordHandshake, message[:3]), // not even the whole length of the message
		tlsRecord(recordHandshake, message[3:40]),
		tlsRecord(recordHandshake, message[40:]),
	)
	for name, tc := range map[string]struct {
		beginning []byte
		pieces    int
	}{
		"one record, one packet":       {inOneRecord, 1},
		"one record, a byte at a time": {inOneRecord, len(inOneRecord)},
		"three records, one packet":    {inThreeRecords, 1},
		"three records, five packets":  {inThreeRecords, 5},
	} {
		t.Run(name, func(t *testing.T) {
			world := &outside{}
			host := startRawHost(t)
			world.host("allowed.example", 443, host.address)
			g := startGateway(t, world, "allowed.example")
			conn := connect(t, g, ServiceTLS)
			behind := []byte("whatever follows the ClientHello")

			for piece := range slices.Chunk(tc.beginning, (len(tc.beginning)+tc.pieces-1)/tc.pieces) {
				if _, err := conn.Write(piece); err != nil {
					t.Fatal(err)
				}
				if tc.pieces > 1 {
					time.Sleep(time.Millisecond) // let the piece leave as a packet of its own
				}
			}
			if _, err := conn.Write(behind); err != nil {
				t.Fatal(err)
			}
			finishSending(t, conn)

			if got, want := host.next(t), slices.Concat(tc.beginning, behind); !bytes.Equal(got, want) {
				t.Errorf("the host received %x, want what the client sent: %x", got, want)
			}
			if reply := readAll(t, conn); reply != rawReply {
				t.Errorf("the client received %q, want the reply of the host %q", reply, rawReply)
			}
		})
	}
}

// The server name in a handshake is compared the way DNS compares names.
func TestServerNameIsComparedWithoutRegardToCaseOrAFinalDot(t *testing.T) {
	for _, name := range []string{"ALLOWED.Example", "allowed.example."} {
		t.Run(name, func(t *testing.T) {
			world := &outside{}
			host := startRawHost(t)
			world.host("allowed.example", 443, host.address)
			g := startGateway(t, world, "allowed.example")
			conn := connect(t, g, ServiceTLS)

			if _, err := conn.Write(clientHello(name)); err != nil {
				t.Fatal(err)
			}
			finishSending(t, conn)

			if got := host.next(t); !bytes.Equal(got, clientHello(name)) {
				t.Errorf("the host received %x, want the ClientHello as sent", got)
			}
		})
	}
}

// A client that connects and does not name a host does not hold a connection
// open for ever.
func TestConnectionThatNamesNoHostInTimeIsClosed(t *testing.T) {
	for _, service := range []Service{ServiceTLS, ServiceHTTP} {
		t.Run(string(service), func(t *testing.T) {
			world := &outside{}
			g := startLimitedGateway(t, world, impatient, "allowed.example")
			// The gateway counts from the moment it takes the connection,
			// which is not before this one.
			began := time.Now()
			conn := connect(t, g, service)

			answer := untilClosed(t, conn, patience)

			if len(answer) != 0 {
				t.Errorf("the gateway answered %q to a silent connection, want nothing", answer)
			}
			if waited := time.Since(began); waited < impatient.naming {
				t.Errorf("the gateway closed the connection after %v, want it to wait %v for the client", waited, impatient.naming)
			}
			world.expectUntouched(t)
		})
	}
}

// The time a client has to name its host is counted from the beginning of
// the connection. A client that sends a byte now and then does not get more
// of it, however long it keeps going.
func TestConnectionThatNamesItsHostTooSlowlyIsClosed(t *testing.T) {
	for service, beginning := range map[Service][]byte{
		ServiceTLS:  clientHello("allowed.example"),
		ServiceHTTP: []byte("GET / HTTP/1.1\r\nHost: allowed.example\r\n\r\n"),
	} {
		t.Run(string(service), func(t *testing.T) {
			world := &outside{}
			world.host("allowed.example", httpPort, startHTTPHost(t))
			world.host("allowed.example", tlsPort, startRawHost(t).address)
			g := startLimitedGateway(t, world, impatient, "allowed.example")
			conn := connect(t, g, service)

			// One byte at a time, each well within the time the gateway
			// gives, and all of them together well beyond it.
			for _, each := range beginning {
				if _, err := conn.Write([]byte{each}); err != nil {
					break // the gateway has hung up
				}
				time.Sleep(impatient.naming / 5)
			}
			answer := untilClosed(t, conn, patience)

			world.expectUntouched(t)
			if service == ServiceHTTP {
				if want := "400 Bad Request"; !strings.Contains(string(answer), want) || !strings.Contains(string(answer), "the request is not complete: the empty line that ends its head did not arrive in time") {
					t.Errorf("the gateway answered %q, want %s and the reason", answer, want)
				}
			}
		})
	}
}

func TestHandshakeForAnAllowedHostThatCannotBeReachedIsClosed(t *testing.T) {
	world := &outside{} // knows no host
	g := startGateway(t, world, "allowed.example")
	session := tls.Client(connect(t, g, ServiceTLS), &tls.Config{ServerName: "allowed.example"})

	err := session.Handshake()

	if err == nil {
		t.Fatal("the handshake succeeded without a host")
	}
	// The gateway looked the allowed name up, and found no such host.
	world.expectReached(t, "lookup allowed.example.")
}

func TestClosingTheGatewayEndsItsConnections(t *testing.T) {
	world := &outside{}
	host := startTLSHost(t, "allowed.example")
	world.host("allowed.example", 443, host.address)
	g := startGateway(t, world, "allowed.example")
	session := tls.Client(connect(t, g, ServiceTLS), &tls.Config{ServerName: "allowed.example", RootCAs: host.trust()})
	say(t, session, "hello")
	idle := connect(t, g, ServiceTLS)
	waitForTrackedConnection(t, g, idle)

	closed := make(chan struct{})
	go func() {
		g.Close()
		close(closed)
	}()

	select {
	case <-closed:
	case <-time.After(patience):
		t.Fatal("Close did not return while connections were open")
	}
	for name, conn := range map[string]net.Conn{"forwarded": session, "idle": idle} {
		if got := untilClosed(t, conn, promptly); len(got) != 0 {
			t.Errorf("the %s connection sent %x after Close", name, got)
		}
	}
	if _, err := net.DialTimeout("tcp", endpoint(t, g, ServiceTLS), time.Second); err == nil {
		t.Error("the gateway still accepts connections after Close")
	}
}

// waitForTrackedConnection waits until the server has registered the socket
// it accepted from client. A successful dial can precede that registration.
func waitForTrackedConnection(t *testing.T, g *Gateway, client net.Conn) {
	t.Helper()
	from := client.LocalAddr().String()
	deadline := time.NewTimer(patience)
	defer deadline.Stop()
	poll := time.NewTicker(time.Millisecond)
	defer poll.Stop()
	for {
		g.mu.Lock()
		tracked := false
		for entry := range g.open {
			if conn, ok := entry.closer.(*net.TCPConn); ok && conn.RemoteAddr().String() == from {
				tracked = true
				break
			}
		}
		g.mu.Unlock()
		if tracked {
			return
		}
		select {
		case <-poll.C:
		case <-deadline.C:
			t.Fatalf("the gateway did not register the connection from %s", from)
		}
	}
}

// The gateway handles a limited number of connections at a time; a further
// one waits for its turn and is then served.
func TestConnectionBeyondTheLimitWaitsForItsTurn(t *testing.T) {
	world := &outside{}
	host := startRawHost(t)
	world.host("allowed.example", 443, host.address)
	limits := defaultLimits
	limits.connections = 1
	g := startLimitedGateway(t, world, limits, "allowed.example")
	holding := connect(t, g, ServiceTLS)
	if _, err := holding.Write(clientHello("allowed.example")); err != nil {
		t.Fatal(err)
	}
	// When the first connection reaches the host, it holds the only place.
	host.awaitConnection(t)
	waiting := connect(t, g, ServiceTLS)

	if _, err := waiting.Write(clientHello("allowed.example")); err != nil {
		t.Fatal(err)
	}
	finishSending(t, waiting)
	waitForTrackedConnection(t, g, waiting)
	if err := waiting.SetReadDeadline(time.Now().Add(150 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	var firstByte [1]byte
	if n, err := waiting.Read(firstByte[:]); n != 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("waiting connection read %d bytes, %v while the first held the place", n, err)
	}
	select {
	case <-host.arrived:
		t.Fatal("the waiting connection reached the host before the first released its place")
	default:
	}
	holding.Close()

	reply := untilClosed(t, waiting, patience)
	if string(reply) != rawReply {
		t.Errorf("the waiting connection received %q, want the reply of the host %q", reply, rawReply)
	}
}

// The number of connections a service handles at a time holds over all the
// addresses it listens on, and a service that waits for connections on one
// address keeps no place from another.
func TestLimitOfConnectionsHoldsOverAllAddresses(t *testing.T) {
	second := netip.MustParseAddr("127.0.0.2")
	requireLoopbackAddress(t, second)
	world := &outside{}
	host := startRawHost(t)
	world.host("allowed.example", tlsPort, host.address)
	limits := impatient
	limits.connections = 1
	g, err := start(Config{
		AllowList: allowList(t, "allowed.example"),
		Addresses: []netip.Addr{loopback, second},
		Resolve:   world.resolve,
		Connect:   world.connect,
	}, limits)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	var endpoints []string
	for _, e := range g.Endpoints() {
		if e.Service == ServiceTLS {
			endpoints = append(endpoints, e.Address.String())
		}
	}

	// Each address in turn is served at once, although the service has one
	// place and waits for connections on both addresses.
	for _, address := range endpoints {
		conn, err := net.DialTimeout("tcp", address, patience)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if _, err := conn.Write(clientHello("allowed.example")); err != nil {
			t.Fatal(err)
		}
		finishSending(t, conn)

		if reply := untilClosed(t, conn, promptly); string(reply) != rawReply {
			t.Errorf("the connection to %s received %q, want the reply of the host %q", address, reply, rawReply)
		}
	}

	// A connection that has the one place keeps it from both addresses.
	// The first is forwarded and stays open: the host has it, so it has the
	// place.
	holding, err := net.DialTimeout("tcp", endpoints[0], patience)
	if err != nil {
		t.Fatal(err)
	}
	defer holding.Close()
	if _, err := holding.Write(clientHello("allowed.example")); err != nil {
		t.Fatal(err)
	}
	// Two earlier connections reached the host, then this one.
	for range 3 {
		host.awaitConnection(t)
	}
	waiting, err := net.DialTimeout("tcp", endpoints[1], patience)
	if err != nil {
		t.Fatal(err)
	}
	defer waiting.Close()
	if _, err := waiting.Write(clientHello("allowed.example")); err != nil {
		t.Fatal(err)
	}
	finishSending(t, waiting)

	// The second connection waits while the first holds the place. Allow
	// enough time here for the second host to reply if the limit is broken.
	if err := waiting.SetReadDeadline(time.Now().Add(300 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if early, err := io.ReadAll(waiting); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the connection on the second address got %q, %v while the place was taken, want it to wait", early, err)
	}
	holding.Close()

	if reply := untilClosed(t, waiting, patience); string(reply) != rawReply {
		t.Errorf("the waiting connection received %q, want the reply of the host %q once the place was free", reply, rawReply)
	}
}
