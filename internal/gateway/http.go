package gateway

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
)

// httpProtocol forwards plain HTTP connections by the host named in the
// first request: in its Host header.
var httpProtocol = &protocol{
	service:       ServiceHTTP,
	port:          httpPort,
	readBeginning: readRequestHead,
}

// maxRequestHead is the largest head of a request, its first line and its
// header, that the gateway reads. Common servers accept less.
const maxRequestHead = 65536

var (
	// headEnd is the empty line that ends the head of an HTTP request. HTTP
	// ends every line with a carriage return and a line feed.
	headEnd = []byte("\r\n\r\n")
	// bareEnd is the empty line of a request whose lines end with a line
	// feed alone, as a request typed by hand does.
	bareEnd = []byte("\n\n")
)

// readRequestHead reads the head of the first HTTP request on a connection
// and selects a refusal writer for its method, including on parse errors.
// On success it returns the host and all bytes read, which may include
// bytes beyond the head that must be forwarded with it.
func readRequestHead(r io.Reader) (connectionBeginning, error) {
	chunk := make([]byte, 4096)
	var read []byte
	for {
		n, readErr := r.Read(chunk)
		// An empty line can end in the new bytes only; it may begin in the
		// last three bytes that were there before.
		searchFrom := max(len(read)-len(headEnd)+1, 0)
		read = append(read, chunk[:n]...)
		end := indexFrom(read, headEnd, searchFrom)
		bare := indexFrom(read, bareEnd, searchFrom)
		beginning := connectionBeginning{refuse: refuseRequest}
		if bytes.HasPrefix(read, []byte("HEAD ")) {
			beginning.refuse = refuseHeadRequest
		}

		switch {
		case len(read) > 0 && !isToken(string(read[:1])):
			return beginning, &malformed{"does not begin with an HTTP request line"}
		case bare >= 0 && (end < 0 || bare < end):
			return beginning, &malformed{"ends its lines with a line feed alone; HTTP ends each line with a carriage return and a line feed"}
		case end > maxRequestHead, end < 0 && len(read) >= maxRequestHead+len(headEnd):
			return beginning, &malformed{"has a head that is too large"}
		case end >= 0:
			host, problem := requestHost(string(read[:end]))
			if problem == nil {
				beginning.host, beginning.read = host, read
			}
			return beginning, problem
		case errors.Is(readErr, os.ErrDeadlineExceeded) && len(read) > 0:
			return beginning, &malformed{"is not complete: the empty line that ends its head did not arrive in time"}
		case readErr != nil:
			return beginning, readErr
		}
		// The head goes on; read more.
	}
}

// indexFrom returns where sep first stands in s at or after from, or -1.
func indexFrom(s, sep []byte, from int) int {
	if i := bytes.Index(s[from:], sep); i >= 0 {
		return from + i
	}
	return -1
}

// requestHost returns the host that the head of an HTTP request names. It
// accepts HTTP/1.0 and HTTP/1.1 requests with exactly one Host header. The
// gateway is not a proxy that a program is configured to use: it refuses the
// CONNECT method.
//
// It is strict where a lenient reading could differ from the reading of the
// host: a head that the gateway and the host might split into different
// headers is refused, so that both see the same one Host header.
func requestHost(head string) (string, error) {
	lines := strings.Split(head, "\r\n")
	method, rest, _ := strings.Cut(lines[0], " ")
	target, version, _ := strings.Cut(rest, " ")
	switch {
	case !isToken(method) || target == "" || strings.ContainsAny(lines[0], "\r\n\t\x00"):
		return "", &malformed{"does not begin with an HTTP request line"}
	case version != "HTTP/1.1" && version != "HTTP/1.0":
		return "", &malformed{"is not an HTTP/1.1 or HTTP/1.0 request"}
	case method == "CONNECT":
		return "", &malformed{"uses the CONNECT method, which asks a proxy for a tunnel; the gateway forwards requests that are sent to the host itself"}
	}

	var hosts []string
	for _, line := range lines[1:] {
		name, value, found := strings.Cut(line, ":")
		// A line that begins with a blank continues the line before it, and
		// a name with a character that HTTP does not allow there may be read
		// as another name by the host; the gateway does not guess.
		if !found || !isToken(name) || strings.ContainsAny(value, "\r\n\x00") {
			return "", &malformed{"has a header line the gateway does not understand"}
		}
		if lowerASCII(name) == "host" {
			hosts = append(hosts, strings.Trim(value, " \t"))
		}
	}
	switch len(hosts) {
	case 0:
		return "", &malformed{"has no Host header, so it names no host"}
	case 1:
	default:
		return "", &malformed{"has more than one Host header"}
	}
	named := hosts[0]
	if named == "" {
		return "", &malformed{"has an empty Host header, so it names no host"}
	}

	// A request may carry its whole address in the first line. Then both
	// places must name the same host.
	if !strings.HasPrefix(target, "/") && target != "*" {
		const scheme = "http://"
		if len(target) < len(scheme) || lowerASCII(target[:len(scheme)]) != scheme {
			return "", &malformed{"asks for an address that is not plain HTTP"}
		}
		inAddress := target[len(scheme):]
		if end := strings.IndexAny(inAddress, "/?#"); end >= 0 {
			inAddress = inAddress[:end]
		}
		if lowerASCII(inAddress) != lowerASCII(named) {
			return "", &malformed{"names one host in its first line and another in its Host header"}
		}
	}
	return withoutPort(named)
}

// isToken reports whether s is a token of HTTP, the form of a header name
// (RFC 9110): one or more letters, digits and a few signs, all ASCII.
func isToken(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range []byte(s) {
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		case strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0:
		default:
			return false
		}
	}
	return true
}

// withoutPort returns the host of a Host header without the port that may
// follow it. The gateway forwards plain HTTP to port 80 of the host; it
// refuses a request that names another port there. An omitted or empty
// port means port 80 (RFC 9110). Leading zeros are allowed, so 080 also
// means port 80.
//
// It refuses an address in place of a host name, with words of its own: the
// answer "not on the allow-list" would send a person to the allow-list,
// which holds no addresses. Square brackets stand around an IPv6 address
// and nowhere else, so a name in brackets is refused as well.
func withoutPort(named string) (string, error) {
	const isAddress = "has a Host header that names an address, not a host name; the gateway forwards to hosts by their names"
	host := named
	var port string
	if strings.Contains(named, ":") {
		if _, err := netip.ParseAddr(strings.Trim(named, "[]")); err == nil {
			return "", &malformed{isAddress} // an IPv6 address without a port
		}
		var err error
		if host, port, err = net.SplitHostPort(named); err != nil {
			return "", &malformed{"has a Host header the gateway does not understand"}
		}
	}
	switch _, err := netip.ParseAddr(host); {
	case err == nil:
		return "", &malformed{isAddress}
	case strings.ContainsAny(named, "[]"):
		return "", &malformed{"has a Host header the gateway does not understand"}
	case host == "":
		return "", &malformed{"has a Host header with a port and no host"}
	case port != "" && strings.TrimLeft(port, "0") != strconv.Itoa(httpPort):
		// %q quotes the port, which the client wrote.
		return "", &malformed{fmt.Sprintf("has a Host header that names port %q; the gateway forwards plain HTTP to port 80 only", port)}
	}
	return host, nil
}

// refuseRequest writes the refusal headers and body for a non-HEAD request.
func refuseRequest(w io.Writer, r refusal) bool {
	return writeRequestRefusal(w, r, false)
}

// refuseHeadRequest writes the refusal headers only, as HEAD requires.
func refuseHeadRequest(w io.Writer, r refusal) bool {
	return writeRequestRefusal(w, r, true)
}

// writeRequestRefusal sends an HTTP status and a plain-text explanation.
// For HEAD it sends the same headers and omits the body. It quotes the
// client-supplied host name to escape any control characters.
func writeRequestRefusal(w io.Writer, r refusal, headersOnly bool) (wrote bool) {
	var status, why string
	switch r.reason {
	case notAllowed:
		status = "403 Forbidden"
		why = fmt.Sprintf("the host %q is not on the allow-list of this sandbox", r.host)
	case notReached:
		status = "502 Bad Gateway"
		why = fmt.Sprintf("the host %q is on the allow-list of this sandbox, but the gateway could not reach it: %s", r.host, r.detail)
	default:
		status = "400 Bad Request"
		why = "the request " + r.detail
	}
	body := "prompt-jail: " + why + ".\n"
	length := len(body)
	if headersOnly {
		body = ""
	}
	// The client may be gone; then the answer is lost with the connection.
	_, err := fmt.Fprintf(w, "HTTP/1.1 %s\r\n"+
		"Content-Type: text/plain; charset=utf-8\r\n"+
		"X-Content-Type-Options: nosniff\r\n"+
		"Content-Length: %d\r\n"+
		"Connection: close\r\n"+
		"\r\n%s", status, length, body)
	return err == nil
}

// lowerASCII turns the letters A to Z into lower case and leaves every other
// byte as it is.
func lowerASCII(s string) string {
	lowered := []byte(s)
	for i, c := range lowered {
		if 'A' <= c && c <= 'Z' {
			lowered[i] = c + ('a' - 'A')
		}
	}
	return string(lowered)
}
