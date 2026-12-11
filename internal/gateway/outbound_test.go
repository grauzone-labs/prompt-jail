package gateway

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// The address a name resolves to is not in the hands of whoever wrote the
// allow-list: the name server of an allowed host decides it. An allowed name
// that resolves to an address which is never a host outside the sandbox,
// such as one of the gateway's own machine, is not forwarded, and the
// gateway does not even try to connect.
func TestAllowedNameThatResolvesToNoAddressOutsideIsNotForwarded(t *testing.T) {
	for name, address := range map[string]string{
		"the loopback address":                    "127.0.0.1",
		"another loopback address":                "127.8.9.10",
		"the IPv6 loopback address":               "::1",
		"a loopback address written as IPv6":      "::ffff:127.0.0.1",
		"the metadata service of cloud providers": "169.254.169.254",
		"an IPv6 link-local address":              "fe80::1",
		"the unspecified address":                 "0.0.0.0",
		"a multicast address":                     "224.0.0.251",
	} {
		t.Run(name, func(t *testing.T) {
			world := &outside{}
			world.resolvesTo("allowed.example", address)
			// A server waits where the gateway must not go.
			inside := netip.AddrPortFrom(netip.MustParseAddr(address).Unmap(), 80)
			world.serve(inside.String(), startHTTPHost(t))
			world.serve(netip.AddrPortFrom(netip.MustParseAddr(address), 80).String(), startHTTPHost(t))
			g := startGateway(t, world, "allowed.example")

			status, body := request(t, g, "GET / HTTP/1.1\r\nHost: allowed.example\r\n\r\n")

			if want := `prompt-jail: the host "allowed.example" is on the allow-list of this sandbox, but the gateway could not reach it: its name leads to no address outside the sandbox.` + "\n"; status != http.StatusBadGateway || body != want {
				t.Errorf("response = %d %q, want 502 %q", status, body, want)
			}
			world.expectReached(t, "lookup allowed.example.")
		})
	}
}

func TestHandshakeForAnAllowedNameThatResolvesToNoAddressOutsideIsNotForwarded(t *testing.T) {
	world := &outside{}
	world.resolvesTo("allowed.example", "127.0.0.1")
	host := startRawHost(t)
	world.serve("127.0.0.1:443", host.address)
	g := startGateway(t, world, "allowed.example")
	conn := connect(t, g, ServiceTLS)

	if _, err := conn.Write(clientHello("allowed.example")); err != nil {
		t.Fatal(err)
	}
	answer := untilClosed(t, conn, promptly)

	if len(answer) != 0 {
		t.Errorf("the gateway answered %x, want it to close the connection", answer)
	}
	world.expectReached(t, "lookup allowed.example.")
}

// The gateway has more addresses than those it listens on: every network
// interface of its machine has some. It forwards to none of them.
func TestAllowedNameThatResolvesToAnAddressOfTheGatewaysMachineIsNotForwarded(t *testing.T) {
	var own netip.Addr
	interfaces, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, each := range interfaces {
		network, ok := each.(*net.IPNet)
		if !ok {
			continue
		}
		// One that only this rule refuses.
		if address, ok := netip.AddrFromSlice(network.IP); ok && outsideAddress(address, nil).IsValid() {
			own = address.Unmap()
			break
		}
	}
	if !own.IsValid() {
		t.Skip("this machine has no address besides loopback and link-local ones")
	}
	world := &outside{}
	world.resolvesTo("allowed.example", own.String())
	world.serve(netip.AddrPortFrom(own, 80).String(), startHTTPHost(t))
	g := startGateway(t, world, "allowed.example")

	status, _ := request(t, g, "GET / HTTP/1.1\r\nHost: allowed.example\r\n\r\n")

	if status != http.StatusBadGateway {
		t.Errorf("response = %d, want 502", status)
	}
	world.expectReached(t, "lookup allowed.example.")
}

func TestGatewayCollectsItsInterfaceAddresses(t *testing.T) {
	own, err := systemInterfaceAddresses()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(own, loopback) {
		t.Errorf("interface addresses = %v, want to include %v", own, loopback)
	}
}

func TestInterfaceAddressesNormalizeIPNetAndIPAddr(t *testing.T) {
	interfaces := []net.Addr{
		&net.IPNet{IP: net.IP{192, 0, 2, 1}, Mask: net.CIDRMask(24, 32)},
		&net.IPAddr{IP: net.ParseIP("::ffff:192.0.2.2")},
		&net.IPAddr{IP: net.ParseIP("2001:db8::1")},
		&net.UnixAddr{Name: "not-an-ip"},
	}
	want := []netip.Addr{
		netip.MustParseAddr("192.0.2.1"),
		netip.MustParseAddr("192.0.2.2"),
		netip.MustParseAddr("2001:db8::1"),
	}
	if got := interfaceIPs(interfaces); !slices.Equal(got, want) {
		t.Errorf("interface addresses = %v, want %v", got, want)
	}
}

// After startup the gateway skips a new local address and refuses to
// dial if it cannot read the machine's interface addresses.
func TestGatewayRefusesAnAddressAddedAfterStartup(t *testing.T) {
	newLocal := netip.MustParseAddr("203.0.113.8")
	for _, tt := range []struct {
		name       string
		addresses  []netip.Addr
		addressErr error
		want       unreached
	}{
		{name: "address becomes local", addresses: []netip.Addr{newLocal}, want: noAddressOutside},
		{name: "address check fails", addressErr: errors.New("interface query failed"), want: noAddressCheck},
	} {
		t.Run(tt.name, func(t *testing.T) {
			started := false
			world := &outside{}
			world.resolvesTo("allowed.example", newLocal.String())
			g, err := startWithInterfaceAddresses(Config{
				AllowList: allowList(t, "allowed.example"),
				Addresses: []netip.Addr{loopback},
				Resolve:   world.resolve,
				Connect:   world.connect,
			}, defaultLimits, func() ([]netip.Addr, error) {
				if started {
					return tt.addresses, tt.addressErr
				}
				return nil, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { g.Close() })
			started = true

			conn, err := g.reach("allowed.example", httpPort, hostExplicitlyAllowed)
			if conn != nil {
				conn.Close()
			}
			if err != tt.want {
				t.Errorf("reach returned %v, want %v", err, tt.want)
			}
			world.expectReached(t, "lookup allowed.example.")
		})
	}
}

// A skipped destination cannot hide a failed connection attempt.
func TestMixedLocalAndFailedDestinations(t *testing.T) {
	const local = "203.0.113.8"
	const remote = "203.0.113.9"
	for name, order := range map[string][]string{
		"local first":  {local, remote},
		"remote first": {remote, local},
	} {
		t.Run(name, func(t *testing.T) {
			world := &outside{}
			world.resolvesTo("allowed.example", order...)
			g, err := startWithInterfaceAddresses(Config{
				AllowList: allowList(t, "allowed.example"),
				Addresses: []netip.Addr{loopback},
				Resolve:   world.resolve,
				Connect:   world.connect,
			}, defaultLimits, func() ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr(local)}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { g.Close() })

			conn, err := g.reach("allowed.example", httpPort, hostExplicitlyAllowed)
			if conn != nil {
				conn.Close()
			}
			if err != noConnection {
				t.Errorf("reach returned %v, want %v", err, noConnection)
			}
			world.expectReached(t, "lookup allowed.example.", "connect "+remote+":80")
		})
	}
}

// Once the budget is spent, the HTTP client gets a 502 explaining the
// timeout and the gateway leaves the destination untouched.
func TestNoAttemptAfterOutboundBudgetExpires(t *testing.T) {
	world := &outside{}
	world.resolvesTo("allowed.example", "203.0.113.9")
	limits := defaultLimits
	limits.dial = 0
	g := startLimitedGateway(t, world, limits, "allowed.example")

	status, body := request(t, g, "GET / HTTP/1.1\r\nHost: allowed.example\r\n\r\n")

	if want := `prompt-jail: the host "allowed.example" is on the allow-list of this sandbox, but the gateway could not reach it: the time for connecting ran out.` + "\n"; status != http.StatusBadGateway || body != want {
		t.Errorf("response = %d %q, want 502 %q", status, body, want)
	}
	world.expectReached(t, "lookup allowed.example.")
}

// A resolver error is a timeout if the lookup has spent the budget.
func TestExpiredLookupReportsATimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := &Gateway{
			ctx:    t.Context(),
			limits: limits{dial: time.Second},
			resolve: func(ctx context.Context, _ string) ([]netip.Addr, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			},
		}
		if conn, err := g.reach("allowed.example", httpPort, hostExplicitlyAllowed); conn != nil || err != connectionTimeUp {
			t.Fatalf("reach = %v, %v, want a timeout without a connection", conn, err)
		}
	})
}

// If the budget runs out during a lookup, an interface read or a failed
// dial, no new dial starts, even while deadline cancellation is pending.
func TestGatewayChecksTheDeadlineBeforeDialing(t *testing.T) {
	for _, tt := range []struct {
		name           string
		lookupDelay    time.Duration
		interfaceDelay time.Duration
		dialDelay      time.Duration
		interfaceReads int
		wantReached    []string
	}{
		{name: "during lookup", lookupDelay: 2 * time.Second, wantReached: []string{"lookup allowed.example."}},
		{name: "during interface read", interfaceDelay: 2 * time.Second, interfaceReads: 1, wantReached: []string{"lookup allowed.example."}},
		{name: "during the first dial", dialDelay: 2 * time.Second, interfaceReads: 1, wantReached: []string{"lookup allowed.example.", "connect 203.0.113.8:80"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				parent := delayedDeadlineContext{Context: t.Context(), at: time.Now().Add(time.Second)}
				world := &outside{}
				world.resolvesTo("allowed.example", "203.0.113.8", "203.0.113.9")
				interfaceReads := 0
				g := &Gateway{
					ctx:    parent,
					limits: limits{dial: 2 * time.Second},
					resolve: func(ctx context.Context, name string) ([]netip.Addr, error) {
						time.Sleep(tt.lookupDelay)
						return world.resolve(ctx, name)
					},
					connect: func(ctx context.Context, address netip.AddrPort) (net.Conn, error) {
						time.Sleep(tt.dialDelay)
						return world.connect(ctx, address)
					},
					interfaceAddresses: func() ([]netip.Addr, error) {
						interfaceReads++
						time.Sleep(tt.interfaceDelay)
						return nil, nil
					},
				}

				conn, err := g.reach("allowed.example", httpPort, hostExplicitlyAllowed)
				if conn != nil {
					conn.Close()
					t.Fatal("reach returned a connection after the budget expired")
				}
				if err != connectionTimeUp {
					t.Errorf("reach returned %v, want %v", err, connectionTimeUp)
				}
				if interfaceReads != tt.interfaceReads {
					t.Errorf("interface reads = %d, want %d", interfaceReads, tt.interfaceReads)
				}
				world.expectReached(t, tt.wantReached...)
			})
		})
	}
}

// Even if the connector returns a socket, a dial that exhausted the
// budget must close it without forwarding any bytes.
func TestGatewayClosesADialThatOutlastsItsBudget(t *testing.T) {
	for _, tt := range []struct {
		name                string
		delayedCancellation bool
	}{
		{name: "cancellation delivered"},
		{name: "cancellation delayed", delayedCancellation: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				parent := t.Context()
				dialBudget := time.Second
				if tt.delayedCancellation {
					parent = delayedDeadlineContext{Context: parent, at: time.Now().Add(time.Second)}
					// The earlier parent deadline governs the budget.
					dialBudget = 2 * time.Second
				}
				conn, peer := net.Pipe()
				defer conn.Close()
				defer peer.Close()
				if err := peer.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
					t.Fatal(err)
				}
				world := &outside{}
				world.resolvesTo("allowed.example", "203.0.113.9")
				g := &Gateway{
					ctx:     parent,
					limits:  limits{dial: dialBudget},
					resolve: world.resolve,
					connect: func(context.Context, netip.AddrPort) (net.Conn, error) {
						// Sleep past both deadlines on synctest's simulated
						// clock, which advances once the goroutines are blocked.
						time.Sleep(2 * time.Second)
						return conn, nil
					},
					interfaceAddresses: func() ([]netip.Addr, error) { return nil, nil },
				}

				got, err := g.reach("allowed.example", httpPort, hostExplicitlyAllowed)
				if got != nil {
					got.Close()
					t.Fatal("reach returned a connection after the budget expired")
				}
				if err != connectionTimeUp {
					t.Fatalf("reach returned %v, want %v", err, connectionTimeUp)
				}
				var data [1]byte
				if n, err := peer.Read(data[:]); n != 0 || !errors.Is(err, io.EOF) {
					t.Errorf("the peer received %d bytes, %v, want EOF without any bytes", n, err)
				}
			})
		})
	}
}

// delayedDeadlineContext exposes a deadline without firing a timer when it
// passes, to simulate cancellation that has not been delivered yet.
type delayedDeadlineContext struct {
	context.Context
	at time.Time
}

func (c delayedDeadlineContext) Deadline() (time.Time, bool) { return c.at, true }

// A connection is closed without sending data if its address is local or
// the second interface check cannot read the machine's addresses.
func TestGatewayClosesADialIfItCannotConfirmTheAddressIsOutside(t *testing.T) {
	newLocal := netip.MustParseAddr("203.0.113.8")
	for _, tt := range []struct {
		name       string
		addresses  []netip.Addr
		addressErr error
		want       unreached
	}{
		{name: "address becomes local", addresses: []netip.Addr{newLocal}, want: noAddressOutside},
		{name: "address check fails", addressErr: errors.New("interface query failed"), want: noAddressCheck},
	} {
		t.Run(tt.name, func(t *testing.T) {
			remote, peer := net.Pipe()
			defer remote.Close()
			defer peer.Close()
			if err := peer.SetReadDeadline(time.Now().Add(patience)); err != nil {
				t.Fatal(err)
			}
			dialed := false
			world := &outside{}
			world.resolvesTo("allowed.example", newLocal.String())
			g, err := startWithInterfaceAddresses(Config{
				AllowList: allowList(t, "allowed.example"),
				Addresses: []netip.Addr{loopback},
				Resolve:   world.resolve,
				Connect: func(context.Context, netip.AddrPort) (net.Conn, error) {
					dialed = true
					return remote, nil
				},
			}, defaultLimits, func() ([]netip.Addr, error) {
				if dialed {
					return tt.addresses, tt.addressErr
				}
				return nil, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			defer g.Close()

			conn, err := g.reach("allowed.example", httpPort, hostExplicitlyAllowed)
			if !dialed || conn != nil || err != tt.want {
				t.Fatalf("dialed = %v, reach = %v, %v, want one dial followed by %v", dialed, conn, err, tt.want)
			}
			var data [1]byte
			if n, err := peer.Read(data[:]); n != 0 || !errors.Is(err, io.EOF) {
				t.Errorf("the peer received %d bytes, %v, want EOF without any bytes", n, err)
			}
		})
	}
}

// A name may resolve to several addresses. The gateway connects to those
// outside and leaves out the others.
func TestAllowedNameIsForwardedToItsAddressesOutsideOnly(t *testing.T) {
	world := &outside{}
	world.resolvesTo("allowed.example", "127.0.0.1", "::ffff:203.0.113.9")
	world.serve("127.0.0.1:80", startHTTPHost(t))
	host := startRawHost(t)
	world.serve("203.0.113.9:80", host.address)
	g := startGateway(t, world, "allowed.example")
	conn := connect(t, g, ServiceHTTP)
	sent := "GET / HTTP/1.1\r\nHost: allowed.example\r\n\r\n"

	if _, err := conn.Write([]byte(sent)); err != nil {
		t.Fatal(err)
	}
	finishSending(t, conn)

	if got := host.next(t); !bytes.Equal(got, []byte(sent)) {
		t.Errorf("the host outside received %q, want %q", got, sent)
	}
	world.expectReached(t, "lookup allowed.example.", "connect 203.0.113.9:80")
}

func TestGatewayTriesTheNextAddressOfAHostWhenOneDoesNotAnswer(t *testing.T) {
	world := &outside{}
	world.resolvesTo("allowed.example", "203.0.113.8", "203.0.113.9")
	world.serve("203.0.113.9:80", startHTTPHost(t))
	first := netip.MustParseAddrPort("203.0.113.8:80")
	limits := defaultLimits
	limits.dial = time.Second
	g, err := start(Config{
		AllowList: allowList(t, "allowed.example"),
		Addresses: []netip.Addr{loopback},
		Resolve:   world.resolve,
		Connect: func(ctx context.Context, address netip.AddrPort) (net.Conn, error) {
			if address == first {
				// Record the attempt using the fake, which has no server here.
				_, _ = world.connect(ctx, address)
				<-ctx.Done()
				return nil, ctx.Err()
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return world.connect(ctx, address)
		},
	}, limits)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()

	status, body := request(t, g, "GET /page HTTP/1.1\r\nHost: allowed.example\r\nConnection: close\r\n\r\n")

	if want := "the host served allowed.example/page\n"; status != http.StatusOK || body != want {
		t.Errorf("response = %d %q, want 200 %q", status, body, want)
	}
	world.expectReached(t, "lookup allowed.example.", "connect 203.0.113.8:80", "connect 203.0.113.9:80")
}

// A host in a company network has a private address, and a user may allow
// it by name.
func TestAllowedNameThatResolvesToAPrivateAddressIsForwarded(t *testing.T) {
	world := &outside{}
	world.resolvesTo("git.corp.example", "10.20.30.40")
	world.serve("10.20.30.40:80", startHTTPHost(t))
	g := startGateway(t, world, "git.corp.example")

	status, _ := request(t, g, "GET / HTTP/1.1\r\nHost: git.corp.example\r\nConnection: close\r\n\r\n")

	if status != http.StatusOK {
		t.Errorf("response = %d, want 200 from the host", status)
	}
	world.expectReached(t, "lookup git.corp.example.", "connect 10.20.30.40:80")
}

// The gateway gives a host a limited time to answer.
func TestAllowedHostThatDoesNotAnswerInTimeIsNotWaitedFor(t *testing.T) {
	world := &outside{}
	world.resolvesTo("allowed.example", "203.0.113.8")
	g, err := start(Config{
		AllowList: allowList(t, "allowed.example"),
		Addresses: []netip.Addr{loopback},
		Resolve:   world.resolve,
		// A host that never answers: the connection attempt ends only when
		// the gateway gives up.
		Connect: func(ctx context.Context, to netip.AddrPort) (net.Conn, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}, impatient)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	began := time.Now()

	status, body := request(t, g, "GET / HTTP/1.1\r\nHost: allowed.example\r\n\r\n")

	if want := `prompt-jail: the host "allowed.example" is on the allow-list of this sandbox, but the gateway could not reach it: the time for connecting ran out.` + "\n"; status != http.StatusBadGateway || body != want {
		t.Errorf("response = %d %q, want 502 %q", status, body, want)
	}
	// That an answer came at all shows that the gateway gave up: this host
	// answers only once the gateway does.
	if waited := time.Since(began); waited < impatient.dial {
		t.Errorf("the gateway answered after %v, want it to give the host %v", waited, impatient.dial)
	}
}

func TestPromptConnectionRefusalIsNotATimeout(t *testing.T) {
	world := &outside{}
	world.resolvesTo("allowed.example", "203.0.113.8")
	g := startGateway(t, world, "allowed.example")

	status, body := request(t, g, "GET / HTTP/1.1\r\nHost: allowed.example\r\n\r\n")
	if status != http.StatusBadGateway || !strings.Contains(body, "every connection attempt failed") {
		t.Errorf("response = %d %q, want 502 with a connection failure", status, body)
	}
	world.expectReached(t, "lookup allowed.example.", "connect 203.0.113.8:80")
}

func TestFullModeExcludesKnownIPv6TransitionRangesFromPublicDestinations(t *testing.T) {
	for _, address := range []string{
		"64:ff9b::c000:201",
		"64:ff9b:1::1",
		"2001:0:1::1",
		"2002:c000:201::1",
	} {
		if publicAddress(netip.MustParseAddr(address)) {
			t.Errorf("%s is an IPv6 transition address, want an explicit grant in full mode", address)
		}
	}
}

func TestGatewayForwardsOnlyToAddressesOutsideTheSandbox(t *testing.T) {
	own := []netip.Addr{netip.MustParseAddr("10.89.0.2"), netip.MustParseAddr("fd00:89::2")}
	for address, want := range map[string]bool{
		"93.184.215.14":        true,
		"2606:4700::6810:84e5": true,
		// A host in a company network is one a user may allow by name.
		"10.20.30.40":      true,
		"192.168.1.20":     true,
		"fd12:3456::1":     true,
		"10.89.0.3":        true,  // a neighbour of the gateway, not the gateway
		"127.0.0.1":        false, // loopback
		"127.8.9.10":       false,
		"::1":              false,
		"::ffff:127.0.0.1": false, // an IPv4 address written as IPv6
		"0.0.0.0":          false, // unspecified
		"::":               false,
		"169.254.169.254":  false, // link-local: the metadata service of several cloud providers
		"fe80::1":          false,
		"fe80::1%eth0":     false,
		"224.0.0.251":      false, // multicast
		"ff02::fb":         false,
		"10.89.0.2":        false, // the gateway's own
		"::ffff:10.89.0.2": false,
		"fd00:89::2":       false,
	} {
		if got := outsideAddress(netip.MustParseAddr(address), own); got.IsValid() != want {
			t.Errorf("outsideAddress(%s) = %v, want a valid address: %v", address, got, want)
		}
	}
}

func startGatewayWithSystemOutbound(t *testing.T, name string) *Gateway {
	t.Helper()
	g, err := Start(Config{AllowList: allowList(t, name), Addresses: []netip.Addr{loopback}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { g.Close() })
	return g
}

func TestDefaultConnectorOpensAConnectionToTheAddressItIsGiven(t *testing.T) {
	g := startGatewayWithSystemOutbound(t, "allowed.example")
	host := startRawHost(t)
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()

	// Exercise the connector selected by Start directly because forwarding
	// refuses loopback targets before calling it.
	conn, err := g.connect(ctx, netip.MustParseAddrPort(host.address))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	finishSending(t, conn)

	if got := string(host.next(t)); got != "hello" {
		t.Errorf("the server received %q, want what was sent over the connection", got)
	}
}

func TestSystemConnectGivesUpWhenItsTimeIsUp(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	conn, err := systemConnect(ctx, netip.MustParseAddrPort(startRawHost(t).address))

	if err == nil {
		conn.Close()
		t.Error("connected although the time was up, want an error")
	}
}

func TestDefaultResolverLooksUpAnAllowedHost(t *testing.T) {
	const name = "fixture.prompt-jail.test"
	server, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() {
		server.Close()
		<-done
	})
	go func() {
		defer close(done)
		var packet [1232]byte
		for {
			n, from, err := server.ReadFromUDPAddrPort(packet[:])
			if err != nil {
				return
			}
			var query dnsmessage.Message
			if err := query.Unpack(packet[:n]); err != nil || len(query.Questions) != 1 {
				t.Errorf("decode DNS query: %v, questions: %v", err, query.Questions)
				return
			}
			question := query.Questions[0]
			reply := dnsmessage.Message{
				Header:    dnsmessage.Header{ID: query.ID, Response: true, RecursionAvailable: true},
				Questions: query.Questions,
			}
			if question.Name.String() == name+"." && question.Type == dnsmessage.TypeA {
				reply.Answers = []dnsmessage.Resource{{
					Header: dnsmessage.ResourceHeader{Name: question.Name, Class: dnsmessage.ClassINET, TTL: 60},
					Body:   &dnsmessage.AResource{A: [4]byte{127, 0, 0, 1}},
				}}
			}
			data, err := reply.Pack()
			if err == nil {
				_, err = server.WriteToUDPAddrPort(data, from)
			}
			if err != nil {
				t.Errorf("send DNS reply: %v", err)
				return
			}
		}
	}()
	// Keep the real lookup and redirect its DNS transport. Keep this test
	// sequential so the runner waits for its cleanup before parallel tests.
	resolver := net.DefaultResolver
	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			// Go uses packet framing for a PacketConn even when the
			// system resolver configuration requests TCP (options use-vc).
			var dialer net.Dialer
			return dialer.DialContext(ctx, "udp4", server.LocalAddr().String())
		},
	}
	t.Cleanup(func() { net.DefaultResolver = resolver })
	g := startGatewayWithSystemOutbound(t, name)

	status, body := request(t, g, "GET / HTTP/1.1\r\nHost: "+name+"\r\n\r\n")

	if status != http.StatusBadGateway || !strings.Contains(body, "its name leads to no address outside the sandbox") {
		t.Errorf("response = %d %q, want 502 after resolving the name to loopback", status, body)
	}
}

// Guard against use of common network APIs outside outbound.go, where the
// gateway does lookups and opens connections only after its access checks. This
// source check complements the assertions about actual DNS behavior.
func TestOnlyTheOutboundCodeLooksUpNamesAndOpensConnections(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("the files of the package: %v, %v", files, err)
	}
	reachingOut := regexp.MustCompile(`\b(Dial\w*|Dialer|Resolver|DefaultResolver|Lookup\w*|ListenPacket|WriteTo\w*|WriteMsg\w*|http\.|exec\.|syscall\.|unix\.)`)
	found := false
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		code, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		found = found || file == "outbound.go"
		if file == "outbound.go" {
			if !reachingOut.Match(code) {
				t.Error("outbound.go no longer looks up names or opens connections; this test looks for the wrong words")
			}
			continue
		}
		for number, line := range strings.Split(string(code), "\n") {
			// DNS can send a reply back to the source of the query.
			if text := strings.TrimSpace(line); strings.HasPrefix(text, "//") ||
				file == "dns.go" && text == "_, _ = queries.WriteToUDPAddrPort(answer, from)" {
				continue
			}
			if reachingOut.MatchString(line) {
				t.Errorf("%s:%d reaches out: %s\nLooking up names and opening connections belongs in outbound.go, after the access checks", file, number+1, strings.TrimSpace(line))
			}
		}
	}
	if !found {
		t.Error("outbound.go is not among the files of the package")
	}
}
