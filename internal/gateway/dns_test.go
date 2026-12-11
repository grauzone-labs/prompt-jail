package gateway

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"slices"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// query is one DNS question to the gateway.
type query struct {
	name  string
	qtype dnsmessage.Type
	class dnsmessage.Class
	// edns adds the OPT record with which a resolver announces EDNS(0).
	edns        bool
	udpSize     uint16
	ednsVersion uint8
}

func (q query) message(t testing.TB) []byte {
	t.Helper()
	class := q.class
	if class == 0 {
		class = dnsmessage.ClassINET
	}
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 0x1234, RecursionDesired: true})
	if err := b.StartQuestions(); err != nil {
		t.Fatal(err)
	}
	if err := b.Question(dnsmessage.Question{Name: dnsmessage.MustNewName(q.name), Type: q.qtype, Class: class}); err != nil {
		t.Fatal(err)
	}
	if q.edns {
		if err := b.StartAdditionals(); err != nil {
			t.Fatal(err)
		}
		var header dnsmessage.ResourceHeader
		size := int(q.udpSize)
		if size == 0 {
			size = 1232
		}
		if err := header.SetEDNS0(size, dnsmessage.RCodeSuccess, false); err != nil {
			t.Fatal(err)
		}
		header.TTL = uint32(q.ednsVersion) << 16
		if err := b.OPTResource(header, dnsmessage.OPTResource{}); err != nil {
			t.Fatal(err)
		}
	}
	packed, err := b.Finish()
	if err != nil {
		t.Fatal(err)
	}
	return packed
}

// The two ways to carry a DNS message.
var transports = []string{"udp", "tcp"}

// exchange sends a packed DNS message to the gateway over UDP or TCP and
// returns what comes back, or nil if nothing does within wait.
func exchange(t *testing.T, g *Gateway, transport string, message []byte, wait time.Duration) []byte {
	t.Helper()
	return exchangeAt(t, endpoint(t, g, ServiceDNS), transport, message, wait)
}

func exchangeAt(t *testing.T, address, transport string, message []byte, wait time.Duration) []byte {
	t.Helper()
	conn, err := net.DialTimeout(transport, address, patience)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(wait)); err != nil {
		t.Fatal(err)
	}
	if transport == "tcp" {
		// Over TCP, the length of a message goes before it.
		message = append(binary.BigEndian.AppendUint16(nil, uint16(len(message))), message...)
	}
	if _, err := conn.Write(message); err != nil {
		t.Fatal(err)
	}
	if transport == "tcp" {
		var length [2]byte
		if _, err := io.ReadFull(conn, length[:]); err != nil {
			return nil
		}
		answer := make([]byte, binary.BigEndian.Uint16(length[:]))
		if _, err := io.ReadFull(conn, answer); err != nil {
			t.Fatalf("the answer ends early: %v", err)
		}
		return answer
	}
	answer := make([]byte, 65535)
	n, err := conn.Read(answer)
	if err != nil {
		return nil
	}
	return answer[:n]
}

// DNS sockets that have just been bound start answering only when the
// gateway starts their serve loops.
func TestBoundDNSWaitsForServingToStart(t *testing.T) {
	g := startGateway(t, &outside{}, "allowed.example")
	firstNewEndpoint := len(g.Endpoints())
	serve, err := g.bind(loopback, Ports{})
	if err != nil {
		t.Fatal(err)
	}
	staged := &Gateway{endpoints: g.Endpoints()[firstNewEndpoint:]}
	q := query{name: "allowed.example.", qtype: dnsmessage.TypeA}
	for _, transport := range transports {
		if got := exchange(t, staged, transport, q.message(t), 100*time.Millisecond); got != nil {
			t.Fatalf("%s produced a DNS reply before serving started: %x", transport, got)
		}
	}
	for _, task := range serve {
		g.run(task)
	}
	for _, transport := range transports {
		if answer := ask(t, staged, transport, q); answer.RCode != dnsmessage.RCodeSuccess || len(answer.Answers) != 1 {
			t.Errorf("%s reply after startup: %v, want one address", transport, answer)
		}
	}
}

// ask sends q to the gateway and returns its answer.
func ask(t *testing.T, g *Gateway, transport string, q query) dnsmessage.Message {
	t.Helper()
	return askAt(t, endpoint(t, g, ServiceDNS), transport, q)
}

func askAt(t *testing.T, address, transport string, q query) dnsmessage.Message {
	t.Helper()
	packed := exchangeAt(t, address, transport, q.message(t), patience)
	if packed == nil {
		t.Fatalf("no answer to %+v over %s", q, transport)
	}
	var answer dnsmessage.Message
	if err := answer.Unpack(packed); err != nil {
		t.Fatalf("answer to %+v over %s: %v", q, transport, err)
	}
	if answer.ID != 0x1234 || !answer.Response {
		t.Fatalf("answer to %+v over %s has header %+v, want a response with the ID of the query", q, transport, answer.Header)
	}
	if len(answer.Questions) != 1 || answer.Questions[0].Name.String() != q.name || answer.Questions[0].Type != q.qtype {
		t.Fatalf("answer to %+v over %s repeats the question as %v", q, transport, answer.Questions)
	}
	return answer
}

// addresses returns the addresses in the answers of a DNS message.
func addresses(t *testing.T, answer dnsmessage.Message) []netip.Addr {
	t.Helper()
	var found []netip.Addr
	for _, record := range answer.Answers {
		switch body := record.Body.(type) {
		case *dnsmessage.AResource:
			found = append(found, netip.AddrFrom4(body.A))
		case *dnsmessage.AAAAResource:
			found = append(found, netip.AddrFrom16(body.AAAA))
		default:
			t.Errorf("answer holds a record that is no address: %v", record)
		}
	}
	return found
}

// The first acceptance criterion of issue #9: a name that is not allowed
// gets a negative answer, and no query leaves the gateway.
func TestNameThatIsNotAllowedGetsANegativeAnswerAndNoQueryLeavesTheGateway(t *testing.T) {
	names := []string{
		"refused.example.",
		"www.allowed.example.",          // below an allowed name
		"example.",                      // above an allowed name
		"allowed.example.refused.test.", // an allowed name as the beginning
		"_dmarc.refused.example.",       // not a host name
		".",
	}
	types := []dnsmessage.Type{
		dnsmessage.TypeA, dnsmessage.TypeAAAA, dnsmessage.TypeTXT, dnsmessage.TypeCNAME,
		dnsmessage.TypeMX, dnsmessage.TypeHTTPS, dnsmessage.TypeALL,
	}
	for _, transport := range transports {
		t.Run(transport, func(t *testing.T) {
			world := &outside{}
			g := startGateway(t, world, "allowed.example")

			for _, name := range names {
				for _, qtype := range types {
					answer := ask(t, g, transport, query{name: name, qtype: qtype})

					if answer.RCode != dnsmessage.RCodeNameError || len(answer.Answers) != 0 {
						t.Errorf("%s %v: answer %v with %d records, want the negative answer %v without records",
							name, qtype, answer.RCode, len(answer.Answers), dnsmessage.RCodeNameError)
					}
				}
			}
			world.expectUntouched(t)
		})
	}
}

// A gateway that allows nothing is what a sandbox with nothing installed has.
func TestGatewayWithAnEmptyAllowListAnswersEveryNameNegatively(t *testing.T) {
	world := &outside{}
	g := startGateway(t, world)

	answer := ask(t, g, "udp", query{name: "example.com.", qtype: dnsmessage.TypeA})

	if answer.RCode != dnsmessage.RCodeNameError {
		t.Errorf("answer %v, want %v", answer.RCode, dnsmessage.RCodeNameError)
	}
	world.expectUntouched(t)
}

func TestAllowedNameGetsTheAddressOfTheGateway(t *testing.T) {
	for _, transport := range transports {
		t.Run(transport, func(t *testing.T) {
			world := &outside{}
			g := startGateway(t, world, "allowed.example", "second.example")

			// A resolver may spell a name in any mix of upper and lower case.
			for _, name := range []string{"allowed.example.", "second.example.", "ALLOWED.Example."} {
				answer := ask(t, g, transport, query{name: name, qtype: dnsmessage.TypeA})

				if got := addresses(t, answer); answer.RCode != dnsmessage.RCodeSuccess || !slices.Equal(got, []netip.Addr{loopback}) {
					t.Errorf("%s: answer %v with addresses %v, want %v with the gateway's own address %v",
						name, answer.RCode, got, dnsmessage.RCodeSuccess, loopback)
				}
			}
			// The gateway looks up nothing for an allowed name either: its
			// answer is its own address.
			world.expectUntouched(t)
		})
	}
}

func TestGatewayAnswersWithIPv4WhenGivenAMappedListenAddress(t *testing.T) {
	g, err := Start(Config{
		AllowList: allowList(t, "allowed.example"),
		Addresses: []netip.Addr{netip.MustParseAddr("::ffff:127.0.0.1")},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { g.Close() })

	a := ask(t, g, "udp", query{name: "allowed.example.", qtype: dnsmessage.TypeA})
	if got := addresses(t, a); a.RCode != dnsmessage.RCodeSuccess || !slices.Equal(got, []netip.Addr{loopback}) {
		t.Errorf("A answer = %v, addresses %v, want success with %v", a.RCode, got, loopback)
	}
	aaaa := ask(t, g, "udp", query{name: "allowed.example.", qtype: dnsmessage.TypeAAAA})
	if aaaa.RCode != dnsmessage.RCodeSuccess || len(aaaa.Answers) != 0 {
		t.Errorf("AAAA answer = %v, records %v, want success with no records", aaaa.RCode, aaaa.Answers)
	}
}

// For an allowed name, the gateway answers with its own addresses and with
// nothing else: it has no address of a kind it does not listen on, and it
// passes on no record of the real host. The answer then says that the name
// exists but has no record of the kind asked for.
func TestAllowedNameHasNoRecordsBesidesTheAddressesOfTheGateway(t *testing.T) {
	world := &outside{}
	g := startGateway(t, world, "allowed.example")

	for _, qtype := range []dnsmessage.Type{
		dnsmessage.TypeAAAA, // this gateway listens on an IPv4 address only
		dnsmessage.TypeTXT, dnsmessage.TypeCNAME, dnsmessage.TypeMX, dnsmessage.TypeALL,
	} {
		answer := ask(t, g, "udp", query{name: "allowed.example.", qtype: qtype})

		if answer.RCode != dnsmessage.RCodeSuccess || len(answer.Answers) != 0 {
			t.Errorf("%v: answer %v with %d records, want %v without records", qtype, answer.RCode, len(answer.Answers), dnsmessage.RCodeSuccess)
		}
	}
	world.expectUntouched(t)
}

// HTTPS and SVCB records can advertise ECH. The gateway answers these
// questions without records and without asking another resolver.
func TestDNSDoesNotAdvertiseECH(t *testing.T) {
	world := &outside{}
	g := startGateway(t, world, "allowed.example")
	for _, transport := range transports {
		for _, qtype := range []dnsmessage.Type{dnsmessage.TypeHTTPS, dnsmessage.TypeSVCB} {
			answer := ask(t, g, transport, query{name: "allowed.example.", qtype: qtype})
			if answer.RCode != dnsmessage.RCodeSuccess || len(answer.Answers)+len(answer.Authorities)+len(answer.Additionals) != 0 {
				t.Errorf("%s %v reply = %+v, want success with no records", transport, qtype, answer)
			}
		}
	}
	world.expectUntouched(t)
}

func TestGatewayOnAnIPv6AddressAnswersWithIt(t *testing.T) {
	ipv6 := netip.IPv6Loopback()
	requireLoopbackAddress(t, ipv6)
	g, err := Start(Config{AllowList: allowList(t, "allowed.example"), Addresses: []netip.Addr{loopback, ipv6}})
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()

	endpoints := g.Endpoints()
	index := slices.IndexFunc(endpoints, func(endpoint Endpoint) bool {
		return endpoint.Service == ServiceDNS && endpoint.Address.Addr() == ipv6
	})
	if index == -1 {
		t.Fatal("the gateway did not announce a DNS endpoint on IPv6")
	}
	for _, transport := range transports {
		for qtype, want := range map[dnsmessage.Type]netip.Addr{dnsmessage.TypeA: loopback, dnsmessage.TypeAAAA: ipv6} {
			answer := askAt(t, endpoints[index].Address.String(), transport, query{name: "allowed.example.", qtype: qtype})

			if got := addresses(t, answer); !slices.Equal(got, []netip.Addr{want}) {
				t.Errorf("%s %v: addresses %v, want %v", transport, qtype, got, want)
			}
		}
	}
}

// A reply must fit its transport, including under smaller EDNS UDP limits.
func TestDNSAnswersFitTheTransport(t *testing.T) {
	for _, tt := range []struct {
		name        string
		transport   dnsTransport
		ednsSize    uint16
		recordCount int
		wantLimit   int
		truncated   bool
		rcode       dnsmessage.RCode
	}{
		{name: "plain UDP", transport: dnsOverUDP, recordCount: 40, wantLimit: 512, truncated: true},
		{name: "EDNS fits more records", transport: dnsOverUDP, ednsSize: 1232, recordCount: 40, wantLimit: 1232},
		{name: "client UDP limit", transport: dnsOverUDP, ednsSize: 800, recordCount: 40, wantLimit: 800, truncated: true},
		{name: "EDNS minimum", transport: dnsOverUDP, ednsSize: 256, recordCount: 10, wantLimit: 512},
		{name: "server UDP limit", transport: dnsOverUDP, ednsSize: 4096, recordCount: 60, wantLimit: 1232, truncated: true},
		{name: "TCP retry is complete", transport: dnsOverTCP, ednsSize: 512, recordCount: 40, wantLimit: 65535},
		{name: "TCP answer exceeds its frame", transport: dnsOverTCP, ednsSize: 512, recordCount: 2340, wantLimit: 65535, rcode: dnsmessage.RCodeServerFailure},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Exercise encoding without opening thousands of listeners.
			g := &Gateway{outbound: outboundAccess{allowList: allowList(t, "allowed.example")}}
			for i := range tt.recordCount {
				ip := [16]byte{0x20, 1, 0x0d, 0xb8}
				binary.BigEndian.PutUint16(ip[14:], uint16(i))
				g.addresses = append(g.addresses, netip.AddrFrom16(ip))
			}
			q := query{name: "allowed.example.", qtype: dnsmessage.TypeAAAA, edns: tt.ednsSize != 0, udpSize: tt.ednsSize}
			packet := g.answer(q.message(t), tt.transport)
			if len(packet) > tt.wantLimit {
				t.Errorf("answer is %d bytes, want at most %d", len(packet), tt.wantLimit)
			}
			var answer dnsmessage.Message
			if err := answer.Unpack(packet); err != nil {
				t.Fatal(err)
			}
			if answer.Truncated != tt.truncated || answer.RCode != tt.rcode {
				t.Errorf("answer truncated = %v, code = %v, want %v, %v", answer.Truncated, answer.RCode, tt.truncated, tt.rcode)
			}
			want := g.addresses
			if tt.truncated || tt.rcode != dnsmessage.RCodeSuccess {
				want = nil
			}
			if got := addresses(t, answer); !slices.Equal(got, want) {
				t.Errorf("got %d address records, want %d in order", len(got), len(want))
			}
			if len(answer.Questions) != 1 || answer.Questions[0].Name.String() != q.name {
				t.Errorf("question = %v, want %s", answer.Questions, q.name)
			}
			wantOPT := 0
			if q.edns {
				wantOPT = 1
			}
			if len(answer.Additionals) != wantOPT || wantOPT == 1 && answer.Additionals[0].Header.Type != dnsmessage.TypeOPT {
				t.Errorf("additional records = %v, want %d OPT record(s)", answer.Additionals, wantOPT)
			}
		})
	}
}

// Clients can learn the supported EDNS version from the BADVERS response.
func TestUnsupportedEDNSVersionGetsBADVERS(t *testing.T) {
	const badvers = 16 // the wire value from RFC 6891
	world := &outside{}
	g := startGateway(t, world, "allowed.example")
	for _, transport := range transports {
		answer := ask(t, g, transport, query{name: "allowed.example.", qtype: dnsmessage.TypeA, edns: true, ednsVersion: 1})
		if len(answer.Answers) != 0 || len(answer.Additionals) != 1 {
			t.Fatalf("%s: got %d answers and %d additional records, want only an OPT record", transport, len(answer.Answers), len(answer.Additionals))
		}
		opt := answer.Additionals[0].Header
		if opt.Type != dnsmessage.TypeOPT || uint8(opt.TTL>>16) != 0 || opt.ExtendedRCode(answer.RCode) != badvers {
			t.Errorf("%s: result = %v, OPT = %+v, want BADVERS with version 0", transport, answer.RCode, opt)
		}
	}
	world.expectUntouched(t)
}

func TestMalformedOPTGetsFORMERRWithAnOPTReply(t *testing.T) {
	world := &outside{}
	g := startGateway(t, world, "allowed.example")
	root := dnsmessage.MustNewName(".")
	named := dnsmessage.MustNewName("allowed.example.")
	for _, tt := range []struct {
		name     string
		optOwner dnsmessage.Name
		data     []byte
		code     dnsmessage.RCode
	}{
		{name: "non-root owner", optOwner: named, code: dnsmessage.RCodeFormatError},
		{name: "truncated option header", optOwner: root, data: []byte{0, 3, 0}, code: dnsmessage.RCodeFormatError},
		{name: "option extends into next record", optOwner: root, data: []byte{0, 123, 0, 4, 1}, code: dnsmessage.RCodeFormatError},
		{name: "well-formed unknown option", optOwner: root, data: []byte{255, 254, 0, 1, 23}, code: dnsmessage.RCodeSuccess},
	} {
		t.Run(tt.name, func(t *testing.T) {
			msg := dnsmessage.Message{
				Header:    dnsmessage.Header{ID: 0x1234},
				Questions: []dnsmessage.Question{{Name: named, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}},
				Additionals: []dnsmessage.Resource{
					{Header: dnsmessage.ResourceHeader{Name: tt.optOwner, Class: 4096}, Body: &dnsmessage.UnknownResource{Type: dnsmessage.TypeOPT, Data: tt.data}},
					{Header: dnsmessage.ResourceHeader{Name: named, Class: dnsmessage.ClassINET}, Body: &dnsmessage.TXTResource{TXT: []string{"following record"}}},
				},
			}
			wire, err := msg.Pack()
			if err != nil {
				t.Fatal(err)
			}
			for _, transport := range transports {
				var reply dnsmessage.Message
				if err := reply.Unpack(exchange(t, g, transport, wire, patience)); err != nil {
					t.Fatal(err)
				}
				if reply.RCode != tt.code {
					t.Errorf("%s result = %v, want %v", transport, reply.RCode, tt.code)
				}
				if tt.code == dnsmessage.RCodeFormatError && len(reply.Answers) != 0 {
					t.Errorf("%s malformed query received %d answer records", transport, len(reply.Answers))
				}
				if len(reply.Additionals) != 1 || reply.Additionals[0].Header.Type != dnsmessage.TypeOPT || reply.Additionals[0].Header.Name != root {
					t.Errorf("%s additional records = %v, want one root OPT", transport, reply.Additionals)
				}
			}
		})
	}
	world.expectUntouched(t)
}

func TestOPTOutsideAdditionalGetsFORMERRWithAnOPTReply(t *testing.T) {
	g := startGateway(t, &outside{}, "allowed.example")
	root := dnsmessage.MustNewName(".")
	opt := dnsmessage.Resource{
		Header: dnsmessage.ResourceHeader{Name: root, Class: 1232},
		Body:   &dnsmessage.OPTResource{},
	}
	for _, section := range []string{"Answer", "Authority"} {
		t.Run(section, func(t *testing.T) {
			message := dnsmessage.Message{
				Questions: []dnsmessage.Question{{
					Name: dnsmessage.MustNewName("allowed.example."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET,
				}},
				Additionals: []dnsmessage.Resource{opt},
			}
			if section == "Answer" {
				message.Answers = []dnsmessage.Resource{opt}
			} else {
				message.Authorities = []dnsmessage.Resource{opt}
			}
			packed, err := message.Pack()
			if err != nil {
				t.Fatal(err)
			}
			for _, transport := range transports {
				var reply dnsmessage.Message
				if err := reply.Unpack(exchange(t, g, transport, packed, patience)); err != nil {
					t.Fatal(err)
				}
				if reply.RCode != dnsmessage.RCodeFormatError || len(reply.Answers) != 0 {
					t.Errorf("%s reply = %v, want FORMERR without answers", transport, reply)
				}
				if len(reply.Additionals) != 1 || reply.Additionals[0].Header.Type != dnsmessage.TypeOPT || reply.Additionals[0].Header.Name != root {
					t.Errorf("%s additional records = %v, want one root OPT", transport, reply.Additionals)
				}
			}
		})
	}
}

// A resolver that announces EDNS(0) gets an answer that does the same, so
// that it does not ask again without.
func TestAnswerToAQueryWithEDNSCarriesIt(t *testing.T) {
	g := startGateway(t, &outside{}, "allowed.example")

	for _, name := range []string{"allowed.example.", "refused.example."} {
		for _, edns := range []bool{true, false} {
			answer := ask(t, g, "udp", query{name: name, qtype: dnsmessage.TypeA, edns: edns})

			got := slices.ContainsFunc(answer.Additionals, func(r dnsmessage.Resource) bool {
				return r.Header.Type == dnsmessage.TypeOPT
			})
			if got != edns {
				t.Errorf("%s, query with EDNS %v: answer with EDNS %v", name, edns, got)
			}
		}
	}
}

func TestQueryTheGatewayDoesNotServeGetsAnErrorAnswerAndNothingIsLookedUp(t *testing.T) {
	world := &outside{}
	g := startGateway(t, world, "allowed.example")

	t.Run("a class other than the Internet's", func(t *testing.T) {
		answer := ask(t, g, "udp", query{name: "allowed.example.", qtype: dnsmessage.TypeA, class: dnsmessage.ClassCHAOS})

		if answer.RCode != dnsmessage.RCodeRefused || len(answer.Answers) != 0 {
			t.Errorf("answer %v with %d records, want %v without records", answer.RCode, len(answer.Answers), dnsmessage.RCodeRefused)
		}
	})
	t.Run("an operation other than a query", func(t *testing.T) {
		message := query{name: "allowed.example.", qtype: dnsmessage.TypeA}.message(t)
		message[2] |= 2 << 3 // the operation: a server status request

		rcode := rcodeOf(t, exchange(t, g, "udp", message, patience))

		if rcode != dnsmessage.RCodeNotImplemented {
			t.Errorf("answer %v, want %v", rcode, dnsmessage.RCodeNotImplemented)
		}
	})
	t.Run("two questions in one message", func(t *testing.T) {
		b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 0x1234})
		if err := b.StartQuestions(); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"allowed.example.", "refused.example."} {
			if err := b.Question(dnsmessage.Question{Name: dnsmessage.MustNewName(name), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}); err != nil {
				t.Fatal(err)
			}
		}
		message, err := b.Finish()
		if err != nil {
			t.Fatal(err)
		}

		rcode := rcodeOf(t, exchange(t, g, "udp", message, patience))

		if rcode != dnsmessage.RCodeFormatError {
			t.Errorf("answer %v, want %v", rcode, dnsmessage.RCodeFormatError)
		}
	})
	t.Run("a question that ends early", func(t *testing.T) {
		message := query{name: "allowed.example.", qtype: dnsmessage.TypeA}.message(t)

		rcode := rcodeOf(t, exchange(t, g, "udp", message[:len(message)-3], patience))

		if rcode != dnsmessage.RCodeFormatError {
			t.Errorf("answer %v, want %v", rcode, dnsmessage.RCodeFormatError)
		}
	})
	world.expectUntouched(t)
}

// rcodeOf returns the result code of a packed answer.
func rcodeOf(t *testing.T, packed []byte) dnsmessage.RCode {
	t.Helper()
	if packed == nil {
		t.Fatal("no answer")
	}
	var p dnsmessage.Parser
	header, err := p.Start(packed)
	if err != nil {
		t.Fatalf("answer %x: %v", packed, err)
	}
	if !header.Response || header.ID != 0x1234 {
		t.Fatalf("answer has header %+v, want a response with the ID of the query", header)
	}
	return header.RCode
}

// The gateway stays silent where an answer could only do harm: it answers
// no message that is itself an answer, so that two servers cannot be made to
// answer each other for ever, and none that is shorter than the 12 bytes of
// the header of a DNS message.
func TestMessageThatIsNoQueryGetsNoAnswer(t *testing.T) {
	g := startGateway(t, &outside{}, "allowed.example")
	response := query{name: "allowed.example.", qtype: dnsmessage.TypeA}.message(t)
	response[2] |= 0x80 // the bit that marks a response

	for name, message := range map[string][]byte{
		"a response":                 response,
		"a message of three bytes":   {0x12, 0x34, 0x01},
		"a header that lacks a byte": response[:11],
	} {
		if answer := exchange(t, g, "udp", message, 300*time.Millisecond); answer != nil {
			t.Errorf("%s got the answer %x, want none", name, answer)
		}
	}

	// The gateway still answers.
	ask(t, g, "udp", query{name: "allowed.example.", qtype: dnsmessage.TypeA})
}

func TestDNSConnectionCarriesSeveralQueries(t *testing.T) {
	g := startGateway(t, &outside{}, "allowed.example")
	conn := connect(t, g, ServiceDNS)

	for _, want := range []dnsmessage.RCode{dnsmessage.RCodeSuccess, dnsmessage.RCodeNameError, dnsmessage.RCodeSuccess} {
		name := "allowed.example."
		if want == dnsmessage.RCodeNameError {
			name = "refused.example."
		}
		message := query{name: name, qtype: dnsmessage.TypeA}.message(t)
		writeDNSQuery(t, conn, message)
		answer := readDNSAnswer(t, conn)

		if got := rcodeOf(t, answer); got != want {
			t.Errorf("%s: answer %v, want %v", name, got, want)
		}
	}
}

// writeDNSQuery writes a DNS message with its TCP length prefix.
func writeDNSQuery(t *testing.T, conn net.Conn, message []byte) {
	t.Helper()
	if _, err := conn.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(message))), message...)); err != nil {
		t.Fatal(err)
	}
}

// readDNSAnswer reads one length-prefixed DNS message from a TCP stream.
func readDNSAnswer(t *testing.T, conn net.Conn) []byte {
	t.Helper()
	var length [2]byte
	if _, err := io.ReadFull(conn, length[:]); err != nil {
		t.Fatal(err)
	}
	answer := make([]byte, binary.BigEndian.Uint16(length[:]))
	if _, err := io.ReadFull(conn, answer); err != nil {
		t.Fatal(err)
	}
	return answer
}

// The gateway handles a limited number of DNS connections at a time. A
// further one waits for its turn, and queries over UDP are answered
// meanwhile.
func TestDNSConnectionBeyondTheLimitWaitsForItsTurn(t *testing.T) {
	limits := defaultLimits
	limits.dnsConnections = 1
	g := startLimitedGateway(t, &outside{}, limits, "allowed.example")
	holding := connect(t, g, ServiceDNS)
	message := query{name: "allowed.example.", qtype: dnsmessage.TypeA}.message(t)
	writeDNSQuery(t, holding, message)
	if code := rcodeOf(t, readDNSAnswer(t, holding)); code != dnsmessage.RCodeSuccess {
		t.Fatalf("the connection holding the place got %v, want success", code)
	}

	overUDP := exchange(t, g, "udp", message, patience)
	if overUDP == nil || rcodeOf(t, overUDP) != dnsmessage.RCodeSuccess {
		t.Fatalf("the query over UDP got the answer %x, want success while the place for connections is taken", overUDP)
	}

	waiting := connect(t, g, ServiceDNS)
	writeDNSQuery(t, waiting, message)
	if err := waiting.SetReadDeadline(time.Now().Add(150 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	var firstByte [1]byte
	if n, err := waiting.Read(firstByte[:]); n != 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("waiting connection read %d bytes, %v, want it to wait while the first holds the place", n, err)
	}
	// Another answer on holding confirms it kept the place through both
	// the UDP exchange and the read deadline on the waiting connection.
	writeDNSQuery(t, holding, message)
	if code := rcodeOf(t, readDNSAnswer(t, holding)); code != dnsmessage.RCodeSuccess {
		t.Fatalf("the connection holding the place got %v, want success", code)
	}
	holding.Close()

	if err := waiting.SetReadDeadline(time.Now().Add(patience)); err != nil {
		t.Fatal(err)
	}
	if code := rcodeOf(t, readDNSAnswer(t, waiting)); code != dnsmessage.RCodeSuccess {
		t.Errorf("the waiting connection got %v after the place was free, want success", code)
	}
}

// A DNS connection that sends nothing does not stay open for ever.
func TestIdleDNSConnectionIsClosed(t *testing.T) {
	g := startLimitedGateway(t, &outside{}, impatient)
	conn := connect(t, g, ServiceDNS)

	answer := untilClosed(t, conn, patience)

	if len(answer) != 0 {
		t.Errorf("the gateway sent %x on an idle connection, want nothing", answer)
	}
}

// Go's own resolver, pointed at the gateway, is a second client that this
// package did not write.
func TestResolverOfAProgramUnderstandsTheAnswers(t *testing.T) {
	g := startGateway(t, &outside{}, "allowed.example")
	resolver := &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, network, endpoint(t, g, ServiceDNS))
		},
	}
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()

	found, err := resolver.LookupHost(ctx, "allowed.example")
	if err != nil || !slices.Equal(found, []string{"127.0.0.1"}) {
		t.Errorf("lookup of an allowed name = %v, %v, want the gateway's address 127.0.0.1", found, err)
	}

	_, err = resolver.LookupHost(ctx, "refused.example")
	var dnsError *net.DNSError
	if !errors.As(err, &dnsError) || !dnsError.IsNotFound {
		t.Errorf("lookup of a name that is not allowed = %v, want a name that does not exist", err)
	}
}
