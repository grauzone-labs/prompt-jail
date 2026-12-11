package gateway

import (
	"encoding/binary"
	"io"
)

// The gateway reads the first message of a TLS handshake, the ClientHello,
// which the client sends in the clear, and nothing else of TLS. It holds no
// key and no certificate and takes no part in a handshake: the handshake
// takes place between the program in the agent container and the named
// host. The one thing the gateway ever sends in TLS is the alert with which
// it refuses a name; see refuseHandshake.

// tlsProtocol forwards TLS connections by the host in the server name
// extension of the ClientHello (SNI, RFC 6066).
var tlsProtocol = &protocol{
	service: ServiceTLS,
	port:    tlsPort,
	readBeginning: func(r io.Reader) (connectionBeginning, error) {
		host, read, err := readClientHello(r)
		return connectionBeginning{host: host, read: read, refuse: refuseHandshake}, err
	},
}

// Sizes and numbers of the TLS record layer and the handshake (RFC 8446).
const (
	recordHeaderSize     = 5
	recordHandshake      = 22
	recordAlert          = 21
	recordMajorVersion   = 3
	maxRecordSize        = 16384
	handshakeHeaderSize  = 4
	handshakeClientHello = 1
	extensionSNI         = 0
	extensionECH         = 0xfe0d // encrypted_client_hello, RFC 9849
	serverNameHostName   = 0
	// maxClientHello is the largest ClientHello the gateway reads. Real ones
	// are a few thousand bytes; a handshake message may claim 16 million.
	maxClientHello = 16384
	// maxHandshakeRead caps the combined size of the records held while
	// reading a ClientHello. The gateway may inspect one more record header
	// to find out whether that record fits.
	maxHandshakeRead = 2 * maxClientHello

	alertFatal            = 2
	alertUnrecognizedName = 112
)

// readClientHello reads TLS records until they hold a whole ClientHello, and
// returns the host name in its server name extension.
// After a HelloRetryRequest, a server does not process an ECH offer if
// the first ClientHello did not carry one (RFC 9849, section 7.1.1).
func readClientHello(r io.Reader) (host string, read []byte, err error) {
	// A handshake message may be spread over several records.
	var message []byte
	for {
		header := make([]byte, recordHeaderSize)
		if _, err := io.ReadFull(r, header); err != nil {
			return "", nil, err
		}
		size := int(binary.BigEndian.Uint16(header[3:]))
		switch {
		case header[0] != recordHandshake:
			return "", nil, &malformed{"does not begin with a TLS handshake record"}
		case header[1] != recordMajorVersion:
			// ClientHello records can advertise different legacy minor
			// versions. The gateway only needs to recognize the record format.
			return "", nil, &malformed{"is of a TLS version the gateway does not know"}
		case size == 0 || size > maxRecordSize:
			return "", nil, &malformed{"has a record of a size TLS does not allow"}
		case len(read)+recordHeaderSize+size > maxHandshakeRead:
			return "", nil, &malformed{"spreads its ClientHello over more records than the gateway reads"}
		}
		fragment := make([]byte, size)
		if _, err := io.ReadFull(r, fragment); err != nil {
			return "", nil, err
		}
		read = append(append(read, header...), fragment...)
		message = append(message, fragment...)

		if len(message) < handshakeHeaderSize {
			continue
		}
		if message[0] != handshakeClientHello {
			return "", nil, &malformed{"does not begin with a ClientHello"}
		}
		length := int(message[1])<<16 | int(message[2])<<8 | int(message[3])
		if length > maxClientHello {
			return "", nil, &malformed{"has a ClientHello that is too large"}
		}
		switch body := message[handshakeHeaderSize:]; {
		case len(body) < length:
			continue
		case len(body) > length:
			return "", nil, &malformed{"has data after the ClientHello"}
		default:
			host, err := serverName(body)
			if err != nil {
				return "", nil, err
			}
			return host, read, nil
		}
	}
}

// serverName returns the host name in the server name extension of a
// ClientHello. The gateway refuses a ClientHello without a host name or
// with an Encrypted Client Hello extension.
func serverName(clientHello []byte) (string, error) {
	rest := cursor(clientHello)
	var sessionID, cipherSuites, compression, extensions cursor
	if !rest.skip(2+32) || // the version and the random bytes
		!rest.vector8(&sessionID) || !rest.vector16(&cipherSuites) || !rest.vector8(&compression) {
		return "", &malformed{"has a ClientHello that ends early"}
	}
	if len(rest) == 0 {
		return "", &malformed{"names no host"}
	}
	if !rest.vector16(&extensions) || len(rest) != 0 {
		return "", &malformed{"has a ClientHello whose extensions do not fit it"}
	}

	var name string
	var found, hasECH bool
	for len(extensions) > 0 {
		var kind uint16
		var content cursor
		if !extensions.uint16(&kind) || !extensions.vector16(&content) {
			return "", &malformed{"has a ClientHello whose extensions do not fit it"}
		}
		if kind != extensionSNI {
			hasECH = hasECH || kind == extensionECH
			continue
		}
		if found {
			return "", &malformed{"names its host twice"}
		}
		found = true
		var names, host cursor
		var nameKind uint8
		if !content.vector16(&names) || len(content) != 0 ||
			!names.uint8(&nameKind) || !names.vector16(&host) {
			return "", &malformed{"has a server name extension that does not fit it"}
		}
		// A host name is the one kind of name TLS defines, and a
		// ClientHello may hold one name of each kind.
		if nameKind != serverNameHostName || len(names) != 0 {
			return "", &malformed{"names more than one host, or something that is no host name"}
		}
		name = string(host)
	}
	// Keep the existing extension errors ahead of the ECH refusal. Outer,
	// inner and GREASE all use this extension type, so its body is irrelevant.
	if hasECH {
		return "", &malformed{"uses Encrypted Client Hello, which the gateway refuses"}
	}
	if !found || name == "" {
		return "", &malformed{"names no host"}
	}
	return name, nil
}

// refuseHandshake ends a handshake that names a host which is not on the
// allow-list. It sends the alert with which a server says that it serves no
// host of that name, so that the program in the agent container reports
// more than a closed connection. An alert before the handshake is not
// encrypted and needs no key.
//
// For every other refusal it sends nothing and the connection just closes:
// a client that the gateway did not understand may not speak TLS at all,
// and TLS has no alert that says that a host could not be reached.
func refuseHandshake(w io.Writer, r refusal) (wrote bool) {
	if r.reason != notAllowed {
		return false
	}
	// The client may be gone; then the alert is lost with the connection.
	// The record uses the TLS 1.2 version and has a two-byte alert body.
	_, err := w.Write([]byte{recordAlert, recordMajorVersion, 3, 0, 2, alertFatal, alertUnrecognizedName})
	return err == nil
}

// cursor reads the fields of a TLS message from its beginning. Each method
// reports whether the field was there in full.
type cursor []byte

func (c *cursor) skip(n int) bool {
	if len(*c) < n {
		return false
	}
	*c = (*c)[n:]
	return true
}

func (c *cursor) uint8(v *uint8) bool {
	if len(*c) < 1 {
		return false
	}
	*v = (*c)[0]
	*c = (*c)[1:]
	return true
}

func (c *cursor) uint16(v *uint16) bool {
	if len(*c) < 2 {
		return false
	}
	*v = binary.BigEndian.Uint16(*c)
	*c = (*c)[2:]
	return true
}

// vector8 reads a field whose length stands before it in one byte.
func (c *cursor) vector8(field *cursor) bool {
	var length uint8
	return c.uint8(&length) && c.take(int(length), field)
}

// vector16 reads a field whose length stands before it in two bytes.
func (c *cursor) vector16(field *cursor) bool {
	var length uint16
	return c.uint16(&length) && c.take(int(length), field)
}

func (c *cursor) take(n int, field *cursor) bool {
	if len(*c) < n {
		return false
	}
	*field = (*c)[:n]
	*c = (*c)[n:]
	return true
}
