package gateway

import (
	"bytes"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/dns/dnsmessage"
)

// The three fuzz tests below test the functions that read what a program in
// the agent container sends, before the gateway has decided anything.
// "go test" runs each with the inputs listed here;
// "go test -fuzz FuzzClientHello ./internal/gateway" and so on let Go search
// for inputs that break what the function promises.

func FuzzClientHello(f *testing.F) {
	whole := clientHello("allowed.example")
	names := serverNames(hostNameEntry("allowed.example"))
	message := handshakeMessage(handshakeClientHello, helloBody(otherExtension, names))
	// Enough small records to fill the read budget before the ClientHello
	// is complete, followed by a record with a body that will not fit.
	longHello := tlsRecord(recordHandshake, []byte{handshakeClientHello, 0, 0x40, 0})
	oneByteRecord := tlsRecord(recordHandshake, []byte{0})
	overBudget := slices.Concat(longHello, bytes.Repeat(oneByteRecord, (maxHandshakeRead-len(longHello))/len(oneByteRecord)),
		tlsRecord(recordHandshake, make([]byte, 32)))
	for _, seed := range [][]byte{
		whole,
		whole[:len(whole)/2],
		clientHelloWithExtensions(names, greaseECHExtension()),
		clientHelloWithExtensions(extension(echWireType, []byte{1}), names),
		clientHelloWithExtensions(names, []byte{0xfe, 0x0d, 0, 2, 1}), // truncated ECH extension
		slices.Concat(tlsRecord(recordHandshake, message[:3]), tlsRecord(recordHandshake, message[3:])),
		tlsRecord(recordHandshake, []byte{handshakeClientHello, 0, 0x40, 0x01}),
		tlsRecord(recordHandshake, nil),
		overBudget,
		[]byte("GET / HTTP/1.1\r\nHost: allowed.example\r\n\r\n"),
		nil,
	} {
		f.Add(seed, false)
	}
	f.Add([]byte{1}, true)
	f.Fuzz(func(t *testing.T, sent []byte, asECHPayload bool) {
		if asECHPayload {
			// Use the fuzz bytes as an extension body in an otherwise valid
			// ClientHello. Leave room in the record for the handshake fields.
			payload := sent[:min(len(sent), maxClientHello/2)]
			sent = clientHelloWithExtensions(names, extension(echWireType, payload))
		}
		reader := bytes.NewReader(sent)
		host, read, err := readClientHello(reader)

		limit := maxHandshakeRead
		if err != nil {
			limit += recordHeaderSize
		}
		consumed := len(sent) - reader.Len()
		if consumed > limit {
			t.Errorf("read %d bytes, want at most %d", consumed, limit)
		}
		if err != nil {
			return
		}
		if asECHPayload {
			t.Error("a ClientHello carrying the ECH extension was accepted")
		}
		if host == "" {
			t.Error("a ClientHello was accepted that names no host")
		}
		if !bytes.Equal(read, sent[:consumed]) {
			t.Error("the bytes to forward differ from the bytes consumed")
		}
	})
}

func FuzzRequestHead(f *testing.F) {
	for _, seed := range []string{
		"GET / HTTP/1.1\r\nHost: allowed.example\r\n\r\n",
		"POST /upload HTTP/1.1\r\nHost: allowed.example:80\r\nContent-Length: 4\r\n\r\nbody",
		"GET http://allowed.example/ HTTP/1.0\r\nhost: allowed.example\r\n\r\n",
		"GET / HTTP/1.1\r\nHost: allowed.example\r\nHost: refused.example\r\n\r\n",
		"GET / HTTP/1.1\nHost: allowed.example\n\n",
		"GET / HTTP/1.1\r\nHost\x0c: refused.example\r\nHost: allowed.example\r\n\r\n",
		"CONNECT allowed.example:443 HTTP/1.1\r\nHost: allowed.example:443\r\n\r\n",
		"0 /0000 HTTP/1.0\r\nHost::80\r\n\r\n", // found by fuzzing: a port and no host
		"GET / HTTP/1.1\r\nHost: [allowed.example]:80\r\n\r\n",
		"GET / HTTP/1.1\r\nHost: 192.0.2.1\r\n\r\n",
		"",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, sent []byte) {
		reader := bytes.NewReader(sent)
		beginning, err := readRequestHead(reader)

		if err != nil {
			return
		}
		host, read := beginning.host, beginning.read
		if host == "" || strings.ContainsAny(host, "[]:") {
			t.Errorf("a request was accepted that names %q as its host", host)
		}
		if !bytes.Equal(read, sent[:len(sent)-reader.Len()]) {
			t.Error("the bytes to forward differ from the bytes consumed")
		}
		// Whatever the gateway accepted has exactly one line that a host
		// could take for the Host header, however lenient the host is about
		// upper and lower case.
		head, _, _ := bytes.Cut(read, headEnd)
		hostLines := 0
		for _, line := range strings.Split(string(head), "\r\n")[1:] {
			if name, _, _ := strings.Cut(line, ":"); strings.EqualFold(strings.TrimSpace(name), "host") {
				hostLines++
			}
		}
		if hostLines != 1 {
			t.Errorf("a request with %d Host lines was accepted: %q", hostLines, head)
		}
	})
}

func FuzzDNSQuery(f *testing.F) {
	for _, q := range []query{
		{name: "allowed.example.", qtype: dnsmessage.TypeA},
		{name: "allowed.example.", qtype: dnsmessage.TypeAAAA, edns: true},
		{name: "refused.example.", qtype: dnsmessage.TypeTXT},
		{name: strings.Repeat(strings.Repeat("a", 63)+".", 3) + strings.Repeat("b", 61) + ".", qtype: dnsmessage.TypeA},
		{name: "host.containers.internal.", qtype: dnsmessage.TypeAAAA},
		{name: ".", qtype: dnsmessage.TypeALL, class: dnsmessage.ClassCHAOS},
	} {
		f.Add(q.message(f))
	}
	f.Add([]byte{0x12, 0x34, 0x01})
	list, err := ParseAllowList(strings.NewReader("allowed.example"))
	if err != nil {
		f.Fatal(err)
	}
	addresses := []netip.Addr{loopback, netip.IPv6Loopback()}
	gateways := []*Gateway{
		{outbound: outboundAccess{mode: ModeAllowList, allowList: list}, addresses: addresses},
		{outbound: outboundAccess{mode: ModeFull}, addresses: addresses},
	}
	f.Fuzz(func(t *testing.T, sent []byte) {
		for _, g := range gateways {
			answer := g.answer(sent, dnsOverUDP)

			if answer == nil {
				continue
			}
			var reply dnsmessage.Message
			if err := reply.Unpack(answer); err != nil {
				t.Fatalf("in %s mode the answer %x is no DNS message: %v", g.outbound.mode, answer, err)
			}
			if !reply.Response || len(sent) < 2 || reply.ID != uint16(sent[0])<<8|uint16(sent[1]) {
				t.Errorf("in %s mode the answer has the header %+v, want a response with the ID of the query", g.outbound.mode, reply.Header)
			}
			// Each fixture can add one address record and one OPT record
			// to the question it repeats.
			if limit := 2*len(sent) + 64; len(answer) > limit {
				t.Errorf("in %s mode the answer to %d bytes has %d bytes, want at most %d", g.outbound.mode, len(sent), len(answer), limit)
			}
		}
	})
}
