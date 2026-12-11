package gateway

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// startHTTPHost starts a fake host outside the sandbox that speaks plain
// HTTP. It answers every request with a line that says which host and path
// the request named, and returns its address.
func startHTTPHost(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "the host served %s%s\n", r.Host, r.URL.Path)
	}))
	t.Cleanup(server.Close)
	return server.Listener.Addr().String()
}

// request sends the text of an HTTP request to the gateway and returns the
// response.
func request(t *testing.T, g *Gateway, text string) (status int, body string) {
	t.Helper()
	conn := connect(t, g, ServiceHTTP)
	if _, err := io.WriteString(conn, text); err != nil {
		t.Fatal(err)
	}
	return response(t, conn)
}

// response reads an HTTP response from a connection.
func response(t *testing.T, conn net.Conn) (status int, body string) {
	t.Helper()
	answer, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("response: %v", err)
	}
	defer answer.Body.Close()
	content, err := io.ReadAll(answer.Body)
	if err != nil {
		t.Fatalf("body of the response: %v", err)
	}
	return answer.StatusCode, string(content)
}

// Read the actual wire bytes so a client-side HEAD parser cannot hide a body.
func TestHeadRefusalHasTheGETHeadersAndNoBody(t *testing.T) {
	g := startGateway(t, &outside{}, "allowed.example")
	for _, tt := range []struct {
		status, headers string
	}{
		{status: "400 Bad Request", headers: "Connection: close\r\n"},
		{status: "403 Forbidden", headers: "Host: refused.example\r\n"},
		{status: "502 Bad Gateway", headers: "Host: allowed.example\r\n"},
	} {
		t.Run(tt.status, func(t *testing.T) {
			receive := func(method string) (string, string) {
				t.Helper()
				conn := connect(t, g, ServiceHTTP)
				if _, err := fmt.Fprintf(conn, "%s / HTTP/1.1\r\n%s\r\n", method, tt.headers); err != nil {
					t.Fatal(err)
				}
				finishSending(t, conn)
				header, body, found := strings.Cut(string(untilClosed(t, conn, patience)), "\r\n\r\n")
				if !found || !strings.HasPrefix(header, "HTTP/1.1 "+tt.status+"\r\n") {
					t.Fatalf("%s got %q, want status %s", method, header, tt.status)
				}
				return header, body
			}
			getHeader, getBody := receive("GET")
			headHeader, headBody := receive("HEAD")
			if headHeader != getHeader || getBody == "" || headBody != "" {
				t.Errorf("GET got %q %q, HEAD got %q %q, want the same headers and only GET to get a body",
					getHeader, getBody, headHeader, headBody)
			}
		})
	}
}

// Splitting the final delimiter across reads must leave the size decision
// unchanged for heads at or above the limit.
func TestRequestHeadSizeIsIndependentOfTheReadBoundary(t *testing.T) {
	const prefix = "GET / HTTP/1.1\r\nHost: allowed.example\r\nCookie: "
	for _, extra := range []int{0, 1} {
		head := prefix + strings.Repeat("a", maxRequestHead-len(prefix)+extra)
		for split := range len(headEnd) {
			sent := head + string(headEnd)
			reader := io.MultiReader(strings.NewReader(sent[:len(head)+split]), strings.NewReader(sent[len(head)+split:]))
			beginning, err := readRequestHead(reader)
			if extra == 0 {
				if err != nil || beginning.host != "allowed.example" || string(beginning.read) != sent {
					t.Errorf("split at %d: host = %q, read %d bytes, err = %v, want the complete request", split, beginning.host, len(beginning.read), err)
				}
			} else if err == nil || err.Error() != "has a head that is too large" {
				t.Errorf("one byte over the limit, split at %d: got %v, want size refusal", split, err)
			}
		}
	}
}

func TestHTTPRequestNamingAnAllowedHostReachesThatHost(t *testing.T) {
	for name, text := range map[string]string{
		"a Host header":                       "GET /page HTTP/1.1\r\nHost: allowed.example\r\nConnection: close\r\n\r\n",
		"upper case and a final dot":          "GET /page HTTP/1.1\r\nhost: ALLOWED.Example.\r\nConnection: close\r\n\r\n",
		"the port of plain HTTP":              "GET /page HTTP/1.1\r\nHost: allowed.example:80\r\nConnection: close\r\n\r\n",
		"the port with a leading zero":        "GET /page HTTP/1.1\r\nHost: allowed.example:080\r\nConnection: close\r\n\r\n",
		"an empty port means the HTTP port":   "GET /page HTTP/1.1\r\nHost: allowed.example:\r\nConnection: close\r\n\r\n",
		"an HTTP/1.0 request":                 "GET /page HTTP/1.0\r\nHost: allowed.example\r\n\r\n",
		"the whole address in the first line": "GET http://allowed.example/page HTTP/1.1\r\nHost: allowed.example\r\nConnection: close\r\n\r\n",
		"a request with a body":               "POST /page HTTP/1.1\r\nHost: allowed.example\r\nContent-Length: 5\r\nConnection: close\r\n\r\nhello",
	} {
		t.Run(name, func(t *testing.T) {
			world := &outside{}
			world.host("allowed.example", 80, startHTTPHost(t))
			g := startGateway(t, world, "allowed.example")

			status, body := request(t, g, text)

			if status != http.StatusOK || !strings.HasPrefix(strings.ToLower(body), "the host served allowed.example") || !strings.HasSuffix(body, "/page\n") {
				t.Errorf("response = %d %q, want 200 from the host", status, body)
			}
			world.expectReached(t, "lookup allowed.example.", "connect 203.0.113.1:80")
		})
	}
}

// What follows the head of the first request is passed on unchanged, also
// when it arrives in the same packet, and the reply comes back once the
// client has said that it is done.
func TestHTTPConnectionIsPassedOnUnchangedAfterTheFirstHead(t *testing.T) {
	world := &outside{}
	host := startRawHost(t)
	world.host("allowed.example", 80, host.address)
	g := startGateway(t, world, "allowed.example")
	conn := connect(t, g, ServiceHTTP)
	sent := "POST /upload HTTP/1.1\r\nHost: allowed.example\r\nContent-Length: 4\r\n\r\nbody" +
		"GET /second HTTP/1.1\r\nHost: allowed.example\r\n\r\n"

	if _, err := io.WriteString(conn, sent); err != nil {
		t.Fatal(err)
	}
	finishSending(t, conn)

	if got := string(host.next(t)); got != sent {
		t.Errorf("the host received %q, want what the client sent: %q", got, sent)
	}
	if reply := readAll(t, conn); reply != rawReply {
		t.Errorf("the client received %q, want the reply of the host %q", reply, rawReply)
	}
}

func TestHTTPRequestNamingAHostThatIsNotAllowedIsRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		host string
		want string // how the response names the host
	}{
		"another host":                {"refused.example", `"refused.example"`},
		"a host below an allowed one": {"www.allowed.example", `"www.allowed.example"`},
		// ESC c resets a terminal.
		"a name with an escape sequence": {"refused\x1bc.example", `"refused\x1bc.example"`},
	} {
		t.Run(name, func(t *testing.T) {
			world := &outside{}
			world.host("allowed.example", 80, startHTTPHost(t))
			world.host("refused.example", 80, startHTTPHost(t))
			g := startGateway(t, world, "allowed.example")

			status, body := request(t, g, "GET / HTTP/1.1\r\nHost: "+tc.host+"\r\n\r\n")

			if want := "prompt-jail: the host " + tc.want + " is not on the allow-list of this sandbox.\n"; status != http.StatusForbidden || body != want {
				t.Errorf("response = %d %q, want 403 %q", status, body, want)
			}
			world.expectUntouched(t)
		})
	}
}

func TestHTTPRequestTheGatewayCannotReadIsRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		text string
		want string // what the response says about the request
	}{
		"no Host header": {
			"GET / HTTP/1.1\r\nAccept: */*\r\n\r\n",
			"has no Host header, so it names no host",
		},
		"an empty Host header": {
			"GET / HTTP/1.1\r\nHost: \r\n\r\n",
			"has an empty Host header, so it names no host",
		},
		"two Host headers": {
			"GET / HTTP/1.1\r\nHost: allowed.example\r\nHost: refused.example\r\n\r\n",
			"has more than one Host header",
		},
		"the same Host header twice": {
			"GET / HTTP/1.1\r\nHost: allowed.example\r\nhost: allowed.example\r\n\r\n",
			"has more than one Host header",
		},
		"a Host header on a continued line": {
			"GET / HTTP/1.1\r\nAccept: */*\r\n Host: refused.example\r\nHost: allowed.example\r\n\r\n",
			"has a header line the gateway does not understand",
		},
		"a blank before the colon": {
			"GET / HTTP/1.1\r\nHost : allowed.example\r\n\r\n",
			"has a header line the gateway does not understand",
		},
		"a line break without a carriage return": {
			"GET / HTTP/1.1\r\nAccept: */*\nHost: refused.example\r\nHost: allowed.example\r\n\r\n",
			"has a header line the gateway does not understand",
		},
		"a header name with a character that is no part of a name": {
			"GET / HTTP/1.1\r\nHost\x0c: refused.example\r\nHost: allowed.example\r\n\r\n",
			"has a header line the gateway does not understand",
		},
		"a header name with a letter outside ASCII": {
			// The long s, which Go's general comparison takes for an s.
			"GET / HTTP/1.1\r\nHo\u017ft: refused.example\r\nHost: allowed.example\r\n\r\n",
			"has a header line the gateway does not understand",
		},
		"lines that end with a line feed alone": {
			"GET / HTTP/1.1\nHost: allowed.example\n\n",
			"ends its lines with a line feed alone; HTTP ends each line with a carriage return and a line feed",
		},
		"another port": {
			"GET / HTTP/1.1\r\nHost: allowed.example:8080\r\n\r\n",
			`has a Host header that names port "8080"; the gateway forwards plain HTTP to port 80 only`,
		},
		"a port with a plus sign": {
			"GET / HTTP/1.1\r\nHost: allowed.example:+80\r\n\r\n",
			`has a Host header that names port "+80"; the gateway forwards plain HTTP to port 80 only`,
		},
		// An address is no host name. The answer says so, and does not send
		// a person to the allow-list, which holds no addresses.
		"an address as host": {
			"GET / HTTP/1.1\r\nHost: 192.0.2.1\r\n\r\n",
			"has a Host header that names an address, not a host name; the gateway forwards to hosts by their names",
		},
		"an address as host, with the port": {
			"GET / HTTP/1.1\r\nHost: 127.0.0.1:8080\r\n\r\n",
			"has a Host header that names an address, not a host name; the gateway forwards to hosts by their names",
		},
		"an IPv6 address as host": {
			"GET / HTTP/1.1\r\nHost: [2001:db8::1]:80\r\n\r\n",
			"has a Host header that names an address, not a host name; the gateway forwards to hosts by their names",
		},
		"an IPv6 address as host, without a port": {
			"GET / HTTP/1.1\r\nHost: [2001:db8::1]\r\n\r\n",
			"has a Host header that names an address, not a host name; the gateway forwards to hosts by their names",
		},
		// The host would read the brackets, the gateway would not.
		"an allowed name in the brackets of an address": {
			"GET / HTTP/1.1\r\nHost: [allowed.example]:80\r\n\r\n",
			"has a Host header the gateway does not understand",
		},
		"an allowed name in brackets, without a port": {
			"GET / HTTP/1.1\r\nHost: [allowed.example]\r\n\r\n",
			"has a Host header the gateway does not understand",
		},
		"a Host header with a port and no host": {
			"GET / HTTP/1.1\r\nHost: :80\r\n\r\n",
			"has a Host header with a port and no host",
		},
		"a Host header with two ports": {
			"GET / HTTP/1.1\r\nHost: allowed.example:80:80\r\n\r\n",
			"has a Host header the gateway does not understand",
		},
		"one host in the first line and another in the Host header": {
			"GET http://refused.example/ HTTP/1.1\r\nHost: allowed.example\r\n\r\n",
			"names one host in its first line and another in its Host header",
		},
		"an address in the first line that is not plain HTTP": {
			"GET https://allowed.example/ HTTP/1.1\r\nHost: allowed.example\r\n\r\n",
			"asks for an address that is not plain HTTP",
		},
		"a request for a tunnel": {
			"CONNECT allowed.example:443 HTTP/1.1\r\nHost: allowed.example:443\r\n\r\n",
			"uses the CONNECT method, which asks a proxy for a tunnel; the gateway forwards requests that are sent to the host itself",
		},
		"HTTP/2 without TLS": {
			"PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n",
			"is not an HTTP/1.1 or HTTP/1.0 request",
		},
		"no request line": {
			"hello\r\nHost: allowed.example\r\n\r\n",
			"does not begin with an HTTP request line",
		},
		"a TLS handshake on the HTTP port": {
			string(clientHello("allowed.example")),
			"does not begin with an HTTP request line",
		},
		"a head larger than the gateway reads": {
			"GET / HTTP/1.1\r\nHost: allowed.example\r\nCookie: " + strings.Repeat("a", maxRequestHead) + "\r\n\r\n",
			"has a head that is too large",
		},
		// The gateway must not wait for the end of a head that is too large
		// already: the test keeps its side of the connection open.
		"a head larger than the gateway reads, without an end": {
			"GET / HTTP/1.1\r\nHost: allowed.example\r\nCookie: " + strings.Repeat("a", maxRequestHead),
			"has a head that is too large",
		},
	} {
		t.Run(name, func(t *testing.T) {
			world := &outside{}
			world.host("allowed.example", 80, startHTTPHost(t))
			world.host("refused.example", 80, startHTTPHost(t))
			g := startGateway(t, world, "allowed.example")

			status, body := request(t, g, tc.text)

			if want := "prompt-jail: the request " + tc.want + ".\n"; status != http.StatusBadRequest || body != want {
				t.Errorf("response = %d %q, want 400 %q", status, body, want)
			}
			world.expectUntouched(t)
		})
	}
}

func TestHTTPRequestForAnAllowedHostThatCannotBeReachedSaysSo(t *testing.T) {
	world := &outside{} // knows no host
	g := startGateway(t, world, "allowed.example")

	status, body := request(t, g, "GET / HTTP/1.1\r\nHost: allowed.example\r\n\r\n")

	if want := `prompt-jail: the host "allowed.example" is on the allow-list of this sandbox, but the gateway could not reach it: no address was found for its name.` + "\n"; status != http.StatusBadGateway || body != want {
		t.Errorf("response = %d %q, want 502 %q", status, body, want)
	}
}

// A program that this package did not write, Go's HTTP client, gets through
// the gateway when it connects to the gateway's address under the name of an
// allowed host, as it does after a DNS answer from the gateway.
func TestHTTPClientOfAProgramReachesAnAllowedHostThroughTheGateway(t *testing.T) {
	world := &outside{}
	world.host("allowed.example", 80, startHTTPHost(t))
	g := startGateway(t, world, "allowed.example")
	client := &http.Client{Timeout: patience, Transport: &http.Transport{
		DisableKeepAlives: true,
		// Whatever the name in the address, connect to the gateway.
		Dial: func(network, _ string) (net.Conn, error) {
			return net.DialTimeout(network, endpoint(t, g, ServiceHTTP), patience)
		},
	}}

	for address, want := range map[string]int{
		"http://allowed.example/page": http.StatusOK,
		"http://refused.example/page": http.StatusForbidden,
	} {
		answer, err := client.Get(address)
		if err != nil {
			t.Fatal(err)
		}
		answer.Body.Close()

		if answer.StatusCode != want {
			t.Errorf("GET %s = %d, want %d", address, answer.StatusCode, want)
		}
	}
}

// The gateway delivers the refusal even while the client is still sending.
func TestRefusalArrivesWhileTheClientIsStillSending(t *testing.T) {
	world := &outside{}
	g := startGateway(t, world, "allowed.example")
	conn := connect(t, g, ServiceHTTP)
	head := "POST /upload HTTP/1.1\r\nHost: refused.example\r\nContent-Length: 32768\r\n\r\n"

	// Leave most of the body unsent and the write side open until the reply.
	if _, err := io.WriteString(conn, head+"body prefix"); err != nil {
		t.Fatal(err)
	}
	status, body := response(t, conn)

	if want := `prompt-jail: the host "refused.example" is not on the allow-list of this sandbox.` + "\n"; status != http.StatusForbidden || body != want {
		t.Errorf("response = %d %q, want 403 %q", status, body, want)
	}
	world.expectUntouched(t)
}
