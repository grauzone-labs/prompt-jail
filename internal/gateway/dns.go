package gateway

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// The gateway is the only resolver the agent container has, and it resolves
// nothing: every answer comes from the allow-list and the gateway's own
// addresses. This file looks nothing up and opens no connection.
//
// What it sends are answers, each to the address a query came from. Over
// UDP that address is whatever the sender wrote into its packet, so a
// program that can forge the sender of a packet could make the gateway send
// an answer, which repeats the question, to an address of its choice. The
// gateway cannot tell on its own; the network that a backend builds around
// it must not let such an answer leave the sandbox.

const (
	// answerLifetime is how many seconds the program that asked may keep the
	// answer for an allowed name. It is short, so that the agent container
	// soon learns the address of a gateway that was replaced.
	answerLifetime = 5
	// maxQuerySize is the largest query the gateway reads over UDP. A query
	// holds one question, whose name is at most 255 bytes long, so real
	// queries are far smaller. 1232 bytes is the size that DNS software has
	// agreed on as safe for one UDP packet on any network.
	maxQuerySize = 1232
	// plainUDPSize is the UDP message limit without EDNS (RFC 1035).
	plainUDPSize = 512
	maxTCPSize   = 65535 // the length field holds two bytes
	// rcodeBadVersion is the extended BADVERS code defined by RFC 6891.
	rcodeBadVersion = dnsmessage.RCode(16)
)

// dnsTransport sets the size rules and fallback for a DNS reply.
type dnsTransport uint8

const (
	// dnsOverTCP is the zero value. Its two-byte length sets the reply limit.
	dnsOverTCP dnsTransport = iota
	// dnsOverUDP limits replies to 512 bytes without EDNS. With EDNS it
	// clamps the client's advertised size to the range 512–1232 bytes.
	dnsOverUDP
)

// answerQueries answers the DNS queries that arrive over UDP.
func (g *Gateway) answerQueries(queries *net.UDPConn) {
	buffer := make([]byte, maxQuerySize)
	for {
		n, from, err := queries.ReadFromUDPAddrPort(buffer)
		if err != nil {
			// Stop if the gateway closed the socket. Retry other read errors.
			if !g.pause() {
				return
			}
			continue
		}
		if answer := g.answer(buffer[:n], dnsOverUDP); answer != nil {
			// An answer that cannot be delivered is lost, as a UDP packet
			// may be; the program asks again.
			_, _ = queries.WriteToUDPAddrPort(answer, from)
		}
	}
}

// acceptQueries answers the DNS queries that arrive over TCP. A connection
// may carry one query after another. It stays open for as long as a next
// query arrives in time, so a sandbox can fill the limits.dnsConnections
// places of its own gateway, and no other's; queries over UDP still get
// their answers then.
func (g *Gateway) acceptQueries(listener *net.TCPListener) {
	g.accept(listener, ServiceDNS, func(conn net.Conn) {
		for {
			// The time for the next query, and for writing its answer.
			if err := conn.SetDeadline(time.Now().Add(g.limits.naming)); err != nil {
				return
			}
			// Over TCP, each message follows its length in two bytes.
			var length [2]byte
			if _, err := io.ReadFull(conn, length[:]); err != nil {
				return
			}
			query := make([]byte, binary.BigEndian.Uint16(length[:]))
			if _, err := io.ReadFull(conn, query); err != nil {
				return
			}
			answer := g.answer(query, dnsOverTCP)
			if len(answer) == 0 || len(answer) > maxTCPSize {
				return
			}
			if _, err := conn.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(answer))), answer...)); err != nil {
				return
			}
		}
	})
}

// answer returns the answer to a DNS query, or nil when the gateway stays
// silent: for a message that is itself an answer, so that two servers
// cannot be made to answer each other for ever, and for one shorter than
// the header of a DNS message, which the gateway cannot read. It also
// stays silent if even its fallback reply cannot be encoded within the
// transport's limit.
//
// A name on the allow-list exists, and its addresses are the gateway's own:
// the agent's connection then arrives at the gateway, which forwards it. Any
// other name does not exist. The gateway asks no other server in either
// case.
//
// The transport sets the size limit. An oversized UDP answer omits its
// address records and sets TC so the client can retry over TCP. An answer
// that exceeds the TCP length field gets a bounded SERVFAIL instead.
//
// The DNS result codes:
//
//   - A name that is not allowed: "name error" (NXDOMAIN), the name does not
//     exist. This also holds for a name above an allowed one, such as
//     example.com when api.example.com is allowed. A resolver that keeps
//     answers could conclude from it that nothing below example.com exists
//     (RFC 8020). The resolvers built into programs and into the C library
//     keep no such conclusions, and an agent container that ran a caching
//     resolver of its own would cut off only itself.
//   - An allowed name, asked for an address: success, with the gateway's
//     addresses of the kind asked for (A for IPv4, AAAA for IPv6).
//   - An allowed name, asked for anything else, or for a kind of address
//     the gateway does not have: success without a record. That is how DNS
//     says "the name exists, but has no record of this type". The gateway
//     passes on no record of the real host.
//   - A question of a class other than the Internet's: "refused". Anything
//     that is not a plain query: "not implemented". A message that the
//     gateway cannot read, that has anything other than one question, or
//     that has a malformed OPT record or more than one: "format error"
//     (FORMERR). An OPT record with an owner other than the DNS root is
//     malformed.
//   - An unsupported EDNS version: the extended result code BADVERS, with
//     an OPT record announcing version 0.
func (g *Gateway) answer(query []byte, transport dnsTransport) []byte {
	var parser dnsmessage.Parser
	asked, err := parser.Start(query)
	if err != nil || asked.Response {
		return nil
	}
	header := dnsmessage.Header{
		ID:               asked.ID,
		Response:         true,
		OpCode:           asked.OpCode,
		RecursionDesired: asked.RecursionDesired,
		// "Recursion available" tells the program that it has reached a
		// server which answers for any name, as the resolver of a network
		// does, although the gateway asks no other server. Without it, Go's
		// resolver, for one, takes an answer without records for a pointer
		// to another server and gives up on this one.
		RecursionAvailable: true,
	}
	size := maxTCPSize
	if transport == dnsOverUDP {
		size = plainUDPSize
	}
	if asked.OpCode != 0 { // anything but a standard query
		return transport.pack(header, dnsmessage.RCodeNotImplemented, nil, nil, false, size)
	}
	question, err := parser.Question()
	if err != nil {
		return transport.pack(header, dnsmessage.RCodeFormatError, nil, nil, false, size)
	}
	if _, err := parser.Question(); err != dnsmessage.ErrSectionDone {
		return transport.pack(header, dnsmessage.RCodeFormatError, nil, nil, false, size)
	}
	edns, err := readEDNS(&parser)
	if err != nil {
		return transport.pack(header, dnsmessage.RCodeFormatError, &question, nil, edns.present, size)
	}
	if transport == dnsOverUDP && edns.present {
		size = min(edns.payloadSize, maxQuerySize)
	}
	if edns.version != 0 {
		return transport.pack(header, rcodeBadVersion, &question, nil, true, size)
	}
	hasEDNS := edns.present
	if question.Class != dnsmessage.ClassINET {
		return transport.pack(header, dnsmessage.RCodeRefused, &question, nil, hasEDNS, size)
	}
	if !g.answersName(question.Name.String()) {
		return transport.pack(header, dnsmessage.RCodeNameError, &question, nil, hasEDNS, size)
	}
	var records []dnsmessage.Resource
	for _, address := range g.addresses {
		if record, ok := addressRecord(question, address); ok {
			records = append(records, record)
		}
	}
	return transport.pack(header, dnsmessage.RCodeSuccess, &question, records, hasEDNS, size)
}

// addressRecord returns the record that answers question with address, if
// question asks for an address of that kind: A for IPv4, AAAA for IPv6.
func addressRecord(question dnsmessage.Question, address netip.Addr) (dnsmessage.Resource, bool) {
	header := dnsmessage.ResourceHeader{Name: question.Name, Class: dnsmessage.ClassINET, TTL: answerLifetime}
	switch {
	case question.Type == dnsmessage.TypeA && address.Is4():
		header.Type = dnsmessage.TypeA
		return dnsmessage.Resource{Header: header, Body: &dnsmessage.AResource{A: address.As4()}}, true
	case question.Type == dnsmessage.TypeAAAA && address.Is6():
		header.Type = dnsmessage.TypeAAAA
		return dnsmessage.Resource{Header: header, Body: &dnsmessage.AAAAResource{AAAA: address.As16()}}, true
	}
	return dnsmessage.Resource{}, false
}

type ednsQuery struct {
	// present also records a malformed OPT so FORMERR includes a reply OPT.
	present     bool
	payloadSize int
	version     uint8
}

// readEDNS reads the rest of the query for EDNS, an extension that lets
// DNS clients and servers negotiate features such as larger UDP messages.
// A client announces its version and receive limit in an OPT record. It
// expects an OPT record in reply, and may retry without EDNS if it gets
// none. This gateway speaks EDNS(0) and advertises maxQuerySize.
func readEDNS(parser *dnsmessage.Parser) (ednsQuery, error) {
	for _, section := range []struct {
		header func() (dnsmessage.ResourceHeader, error)
		skip   func() error
	}{
		{parser.AnswerHeader, parser.SkipAnswer},
		{parser.AuthorityHeader, parser.SkipAuthority},
	} {
		for {
			header, err := section.header()
			if err == dnsmessage.ErrSectionDone {
				break
			}
			if err != nil {
				return ednsQuery{}, err
			}
			if header.Type == dnsmessage.TypeOPT {
				return ednsQuery{present: true}, errors.New("DNS OPT record belongs in the Additional section")
			}
			if err := section.skip(); err != nil {
				return ednsQuery{}, err
			}
		}
	}
	var edns ednsQuery
	for {
		header, err := parser.AdditionalHeader()
		if err == dnsmessage.ErrSectionDone {
			return edns, nil
		}
		if err != nil {
			return edns, err
		}
		if header.Type == dnsmessage.TypeOPT {
			if edns.present {
				return edns, errors.New("DNS query has more than one OPT record")
			}
			edns.present = true
			if header.Name.String() != "." {
				return edns, errors.New("DNS OPT record owner is not the root")
			}
			// Read just this record's data so an option length cannot
			// consume bytes from a following resource record.
			resource, err := parser.UnknownResource()
			if err != nil {
				return edns, err
			}
			if !validEDNSOptions(resource.Data) {
				return edns, errors.New("malformed DNS OPT option data")
			}
			edns.payloadSize = max(int(header.Class), plainUDPSize)
			edns.version = uint8(header.TTL >> 16)
			continue
		}
		if err := parser.SkipAdditional(); err != nil {
			return edns, err
		}
	}
}

// validEDNSOptions checks the framing of each option within one OPT record.
// The gateway ignores well-formed options regardless of their code.
func validEDNSOptions(data []byte) bool {
	const optionHeaderSize = 4 // two bytes each for code and length
	for len(data) != 0 {
		if len(data) < optionHeaderSize {
			return false
		}
		size := int(binary.BigEndian.Uint16(data[2:4]))
		data = data[optionHeaderSize:]
		if size > len(data) {
			return false
		}
		data = data[size:]
	}
	return true
}

// pack builds a DNS answer within the size budget in bytes. It repeats the
// question when available and includes an OPT record for an EDNS reply.
// If the initial reply cannot be encoded within that budget, it omits the
// whole address set and sends a truncated reply on UDP or a server failure
// on TCP. It returns nil if the fallback cannot be encoded within the budget.
func (transport dnsTransport) pack(header dnsmessage.Header, code dnsmessage.RCode, question *dnsmessage.Question, records []dnsmessage.Resource, edns bool, size int) []byte {
	header.RCode = code & 0xf // any high bits go in the OPT record
	message := dnsmessage.Message{Header: header, Answers: records}
	if question != nil {
		message.Questions = []dnsmessage.Question{*question}
	}
	if edns {
		var opt dnsmessage.ResourceHeader
		// All supported result codes fit in the twelve bits used by EDNS.
		_ = opt.SetEDNS0(maxQuerySize, code, false)
		message.Additionals = []dnsmessage.Resource{{Header: opt, Body: &dnsmessage.OPTResource{}}}
	}
	packed, err := message.Pack()
	if err == nil && len(packed) <= size {
		return packed
	}
	// The address records are one set. Omit them all if they do not fit.
	// For UDP, prompt the client to retry over TCP. An answer that cannot
	// fit the TCP length field has no larger transport to retry on.
	message.Answers = nil
	if transport == dnsOverTCP {
		message.RCode = dnsmessage.RCodeServerFailure
	} else {
		message.Truncated = true
	}
	packed, err = message.Pack()
	if err != nil || len(packed) > size {
		return nil
	}
	return packed
}
