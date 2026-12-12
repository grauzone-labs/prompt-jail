package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

func TestTailscaleRequiresAccess(t *testing.T) {
	var stderr bytes.Buffer
	code := run([]string{"--listen", "127.0.0.1", "--tailscale"}, io.Discard, &stderr)
	if code != 2 || !strings.Contains(stderr.String(), "requires --access-config") {
		t.Fatalf("got exit %d, %s", code, &stderr)
	}
}

func tailnetArgs(path string) []string {
	return []string{"--listen", "127.0.0.1", "--access-config", path, "--tailscale", "--dns-port", "0", "--tls-port", "0", "--http-port", "0"}
}

func unexpectedJoin(context.Context, tailscaleAuthKey, uint16) (tailnetEndpoint, error) {
	panic("unexpected join")
}

func requireInboundAccess(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("no inbound access on Windows")
	}
}

func TestTailscaleRequiresPrivatePipe(t *testing.T) {
	requireInboundAccess(t)
	var stderr bytes.Buffer
	file, err := os.CreateTemp(t.TempDir(), "empty")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	code := runGateway(tailnetArgs("unused"), io.Discard, &stderr, file, unexpectedJoin)
	if code != 2 || !strings.Contains(stderr.String(), "pipe") {
		t.Fatalf("got exit %d, %s", code, &stderr)
	}
}

func TestTailscaleRejectsInvalidInput(t *testing.T) {
	requireInboundAccess(t)
	for _, input := range []string{"", " \n", "line\r\n", "two\nlines", "bad\x00input", strings.Repeat("x", 4097)} {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		go func() { defer w.Close(); io.WriteString(w, input) }()
		var stderr bytes.Buffer
		code := runGateway(tailnetArgs("unused"), io.Discard, &stderr, r, unexpectedJoin)
		if code != 1 || !strings.Contains(stderr.String(), "one Tailscale auth key") ||
			!strings.Contains(stderr.String(), "printable ASCII without spaces") || !strings.Contains(stderr.String(), "LF only") {
			t.Fatalf("missing rejection or format guidance for input of length %d", len(input))
		}
	}
}

// Exercise the command, including signal handling, with a loopback listener
// in place of the embedded node. The fake binds the same port on another IP.
func TestTailscaleAccess(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux gateway")
	}
	if path := os.Getenv("PJ_TEST_TAILNET_CONFIG"); path != "" {
		join := func(ctx context.Context, key tailscaleAuthKey, port uint16) (tailnetEndpoint, error) {
			if key == "" || port == 0 {
				return tailnetEndpoint{}, errors.New("missing settings")
			}
			ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.4:%d", port))
			if err != nil {
				return tailnetEndpoint{}, err
			}
			return tailnetEndpoint{listener: ln, node: ln, name: "demo", address: ln.Addr().(*net.TCPAddr).AddrPort()}, nil
		}
		os.Exit(runGateway(tailnetArgs(path), os.Stdout, os.Stderr, os.Stdin, join))
	}
	tool := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Forwarded-For") != "" {
			t.Error("peer details reached tool")
		}
		io.WriteString(w, "editor")
	}))
	tool.Listener.Close()
	var err error
	tool.Listener, err = net.Listen("tcp4", "127.0.0.3:0")
	if err != nil {
		t.Fatal(err)
	}
	tool.Start()
	defer tool.Close()
	token := rand.Text() + rand.Text()
	path := filepath.Join(t.TempDir(), "access.json")
	write := func(ssh bool, port int) {
		body := fmt.Sprintf(`{"listen":"127.0.0.2:0","agent_container":"127.0.0.3","token":%q,"routes":{"editor.localhost":%d},"user_facing_ssh_port":%d,"user_facing_ssh":%t}`, token, tool.Listener.Addr().(*net.TCPAddr).Port, port, ssh)
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ssh, err := net.Listen("tcp4", "127.0.0.3:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ssh.Close()
	port := ssh.Addr().(*net.TCPAddr).Port
	write(false, port)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestTailscaleAccess$")
	cmd.Env = append(os.Environ(), "PJ_TEST_TAILNET_CONFIG="+path)
	key := rand.Text()
	cmd.Stdin = strings.NewReader(key + "\n")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cmd.Process.Signal(os.Interrupt)
		if err := cmd.Wait(); err != nil {
			t.Errorf("gateway shutdown: %v", err)
		}
		if strings.Contains(stderr.String(), key) || strings.Contains(stderr.String(), token) {
			t.Error("private input reached stderr")
		}
	}()
	lines := bufio.NewScanner(out)
	var addr string
	for lines.Scan() {
		if strings.Contains(lines.Text(), key) || strings.Contains(lines.Text(), token) {
			t.Fatal("private input reached stdout")
		}
		if p, ok := strings.CutPrefix(lines.Text(), "Listening for Tailscale access on "); ok {
			addr, _, _ = strings.Cut(p, " ")
			break
		}
	}
	if addr == "" {
		t.Fatal("missing tailnet listener")
	}
	request := func(auth bool) int {
		req, err := http.NewRequestWithContext(ctx, "GET", "http://"+addr, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = "editor.localhost"
		if auth {
			req.SetBasicAuth("prompt-jail", token)
		}
		resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
		if err != nil {
			return 0
		}
		defer resp.Body.Close()
		if resp.StatusCode == 200 {
			body, _ := io.ReadAll(resp.Body)
			if string(body) != "editor" {
				t.Error("wrong tool response")
			}
		}
		return resp.StatusCode
	}
	if request(false) != 401 {
		t.Fatal("missing authentication challenge")
	}
	if request(true) != 200 {
		t.Fatal("tool request on the tailnet listener failed")
	}
	status, closed := tailnetSSH(t, addr, token)
	closed.Close()
	if status != 404 {
		t.Fatal("user-facing SSH was not off by default")
	}
	reload := func(enabled bool) {
		write(enabled, port)
		if err := cmd.Process.Signal(syscall.SIGHUP); err != nil {
			t.Fatal(err)
		}
	}
	reload(true)
	deadline := time.Now().Add(3 * time.Second)
	for {
		status, conn := tailnetSSH(t, addr, token)
		if status == 200 {
			defer conn.Close()
			ssh.(*net.TCPListener).SetDeadline(deadline)
			upstream, err := ssh.Accept()
			if err != nil {
				t.Fatal(err)
			}
			defer upstream.Close()
			upstream.SetDeadline(deadline)
			if _, err := io.WriteString(conn, "hello"); err != nil {
				t.Fatal(err)
			}
			got := make([]byte, 5)
			if _, err := io.ReadFull(upstream, got); err != nil || string(got) != "hello" {
				t.Fatal("SSH bytes did not reach service")
			}
			reload(false)
			if _, err := conn.Read(got); err != io.EOF {
				t.Fatalf("expected SSH revocation, got %v", err)
			}
			break
		}
		conn.Close()
		if status != 404 || time.Now().After(deadline) {
			t.Fatalf("enabling user-facing SSH returned %d", status)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func tailnetSSH(t *testing.T, addr, token string) (int, net.Conn) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	conn.SetDeadline(time.Now().Add(4 * time.Second))
	credential := base64.StdEncoding.EncodeToString([]byte("prompt-jail:" + token))
	if _, err := fmt.Fprintf(conn, "CONNECT prompt-jail-ssh:22 HTTP/1.1\r\nHost: prompt-jail-ssh:22\r\nProxy-Authorization: Basic %s\r\n\r\n", credential); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, conn
}

func TestTailscaleRejectsValueWithoutEcho(t *testing.T) {
	var stderr bytes.Buffer
	value := rand.Text()
	code := run([]string{"--tailscale=" + value}, io.Discard, &stderr)
	if code != 2 || strings.Contains(stderr.String(), value) {
		t.Fatal("unexpected flag value was accepted or disclosed")
	}
}

func tailscaleAccessFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "access.json")
	body := fmt.Sprintf(`{"listen":"127.0.0.2:0","agent_container":"127.0.0.3","token":%q}`, rand.Text()+rand.Text())
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestTailscaleEnrollmentFailureIsPrivate(t *testing.T) {
	requireInboundAccess(t)
	path := tailscaleAccessFile(t)
	key := rand.Text()
	join := func(ctx context.Context, input tailscaleAuthKey, port uint16) (tailnetEndpoint, error) {
		if key != string(input) {
			t.Error("wrong enrollment input")
		}
		return tailnetEndpoint{}, errors.New(string(input))
	}
	inbound := inboundAccess{tailscale: &tailscaleAccess{join: join, key: tailscaleAuthKey(key)}}
	defer inbound.close()
	var stderr bytes.Buffer
	if err := inbound.load(path, allowAccess{}, io.Discard, &stderr); err != nil {
		t.Fatal(err)
	}
	select {
	case <-inbound.tailscale.done:
	case <-time.After(3 * time.Second):
		t.Fatal("enrollment did not finish")
	}
	if !strings.Contains(stderr.String(), "Tailscale access is closed") || strings.Contains(stderr.String(), key) {
		t.Error("enrollment failure missing or leaked private input")
	}
	conn, err := net.DialTimeout("tcp", inbound.server.Address().String(), time.Second)
	if err != nil {
		t.Fatal("enrollment failure stopped the workstation listener")
	}
	conn.Close()
}

func TestWorkstationListenerLossReportsTailscaleAccessRestart(t *testing.T) {
	workstation := &stoppedListener{done: make(chan struct{})}
	close(workstation.done)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	enrollment := &tailscaleAccess{cancel: cancel, done: make(chan struct{})}
	close(enrollment.done)
	inbound := inboundAccess{server: workstation, tailscale: enrollment}
	var stderr bytes.Buffer
	inbound.retireStopped(&stderr, inbound.retryHint())
	if ctx.Err() == nil || !strings.Contains(stderr.String(), "Restart with a fresh Tailscale auth key") {
		t.Error("listener failure must stop Tailscale and explain how to restore access")
	}
}

func TestEnrollmentInputResistsAccidentalFormatting(t *testing.T) {
	input := rand.Text()
	key := readTailscaleAuthKey(strings.NewReader(input))
	if key == "" || strings.Contains(fmt.Sprintf("%v %q %#v", key, key, key), input) {
		t.Error("formatted enrollment input must be redacted")
	}
}

func TestTailscaleCleanupCannotStallShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := &stoppedListener{}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		stalled := &tailscaleAccess{cancel: cancel, done: make(chan struct{})}
		inbound := inboundAccess{server: server, tailscale: stalled}
		finished := make(chan struct{})
		go func() { inbound.close(); close(finished) }()
		time.Sleep(7 * time.Second)
		select {
		case <-finished:
			if ctx.Err() == nil || !server.closed {
				t.Fatal("did not cancel and close access")
			}
		default:
			close(stalled.done)
			t.Error("shutdown still waiting for the library after seven seconds")
		}
	})
}

func TestTailscaleInputLimits(t *testing.T) {
	for _, suffix := range []string{"", "\n"} {
		input := strings.Repeat("x", 4096-len(suffix))
		if string(readTailscaleAuthKey(strings.NewReader(input+suffix))) != input {
			t.Error("rejected input at the 4096-byte limit")
		}
	}
	synctest.Test(t, func(t *testing.T) {
		r, w := io.Pipe()
		defer r.Close()
		defer w.Close()
		start := time.Now()
		if readTailscaleAuthKey(r) != "" || time.Since(start) != 10*time.Second {
			t.Error("expected a refusal after ten seconds without EOF")
		}
	})
}

// If the event loop chooses shutdown before processing an enrollment,
// nothing should announce or leave the pending listener open.
func TestTailscaleShutdownDiscardsPendingAnnouncement(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux gateway")
	}
	path := tailscaleAccessFile(t)
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	joined := make(chan struct{})
	join := func(context.Context, tailscaleAuthKey, uint16) (tailnetEndpoint, error) {
		close(joined)
		return tailnetEndpoint{listener: ln, node: ln, address: ln.Addr().(*net.TCPAddr).AddrPort()}, nil
	}
	inbound := inboundAccess{tailscale: &tailscaleAccess{join: join, key: tailscaleAuthKey(rand.Text())}}
	var stdout bytes.Buffer
	if err := inbound.load(path, allowAccess{}, &stdout, io.Discard); err != nil {
		t.Fatal(err)
	}
	select {
	case <-joined:
	case <-time.After(3 * time.Second):
		inbound.close()
		t.Fatal("enrollment did not start")
	}
	inbound.close()
	if strings.Contains(stdout.String(), "Tailscale") {
		t.Error("announced Tailscale access without the event loop accepting the listener")
	}
	if err := ln.(*net.TCPListener).SetDeadline(time.Now()); !errors.Is(err, net.ErrClosed) {
		t.Error("pending listener was not closed")
	}
}

const unreadStdinSize = 16

// Run the command with its own signal handlers and a private stdin pipe.
// Bound the child lifetime even if a startup failure leaves the event loop running.
func inGatewayProcess(t *testing.T) bool {
	t.Helper()
	if os.Getenv("PJ_TEST_GATEWAY_CASE") == t.Name() {
		return true
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	pattern := "^" + strings.ReplaceAll(regexp.QuoteMeta(t.Name()), "/", "$/^") + "$"
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.v", "-test.run="+pattern)
	cmd.Env = append(os.Environ(), "PJ_TEST_GATEWAY_CASE="+t.Name())
	cmd.Stdin = strings.NewReader(rand.Text()[:unreadStdinSize])
	out, err := cmd.CombinedOutput()
	if err != nil || !bytes.Contains(out, []byte("--- PASS: "+t.Name()+" (")) {
		t.Fatalf("gateway test process did not pass %s: %v\n%s", t.Name(), err, out)
	}
	return false
}

func TestTailscaleOffByDefault(t *testing.T) {
	requireInboundAccess(t)
	if !inGatewayProcess(t) {
		return
	}
	// Supply everything needed to enroll except the opt-in switch.
	args := []string{"--listen", "127.0.0.1", "--access-config", tailscaleAccessFile(t),
		"--dns-port", "0", "--tls-port", "0", "--http-port", "0"}
	process, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	defer process.Release()
	reader, writer := io.Pipe()
	defer reader.Close()
	result := make(chan int, 1)
	var stderr bytes.Buffer
	go func() {
		code := runGateway(args, writer, &stderr, os.Stdin, unexpectedJoin)
		writer.Close()
		result <- code
	}()

	workstation := false
	lines := bufio.NewScanner(reader)
	for lines.Scan() {
		if strings.Contains(lines.Text(), "Tailscale") {
			t.Error("unexpected tailnet listener announcement")
		}
		if strings.HasPrefix(lines.Text(), "Listening for access on ") {
			workstation = true
			if err := process.Signal(os.Interrupt); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	if code := <-result; !workstation || code != 0 {
		t.Errorf("workstation listener announced = %t, exit code = %d", workstation, code)
	}
	if strings.Contains(stderr.String(), "Tailscale") {
		t.Error("unexpected Tailscale diagnostic")
	}
	if remaining, err := io.ReadAll(os.Stdin); err != nil || len(remaining) != unreadStdinSize {
		t.Error("gateway did not leave the stdin pipe intact")
	}
}

type shortOutput struct{}

func (shortOutput) Write(p []byte) (int, error) { return len(p) - 1, nil }

type tailnetAnnouncementOnly struct{ sink io.Writer }

func (w tailnetAnnouncementOnly) Write(p []byte) (int, error) {
	if bytes.HasPrefix(p, []byte("Listening for Tailscale access on ")) {
		return w.sink.Write(p)
	}
	return len(p), nil
}

type closeProbe struct{ closed bool }

func (c *closeProbe) Close() error {
	c.closed = true
	return nil
}

type pendingTailnetListener struct {
	closeProbe
	accepted bool
}

func (l *pendingTailnetListener) Addr() net.Addr { return &net.TCPAddr{} }
func (l *pendingTailnetListener) Accept() (net.Conn, error) {
	l.accepted = true
	return nil, net.ErrClosed
}

func TestTailscaleRequiresSuccessfulAnnouncement(t *testing.T) {
	requireInboundAccess(t)
	for _, failure := range []string{"closed", "blocked", "short"} {
		t.Run(failure, func(t *testing.T) {
			if !inGatewayProcess(t) {
				return
			}
			reader, writer := io.Pipe()
			defer reader.Close()
			defer writer.Close()
			output := tailnetAnnouncementOnly{sink: writer}
			switch failure {
			case "closed":
				reader.Close()
			case "short":
				output.sink = shortOutput{}
			}
			listener := &pendingTailnetListener{}
			node := &closeProbe{}
			join := func(context.Context, tailscaleAuthKey, uint16) (tailnetEndpoint, error) {
				return tailnetEndpoint{listener: listener, node: node, name: "demo"}, nil
			}
			var stderr bytes.Buffer
			code := runGateway(tailnetArgs(tailscaleAccessFile(t)), output, &stderr, os.Stdin, join)
			if code != 1 || !strings.Contains(stderr.String(), "cannot announce Tailscale access") {
				t.Errorf("missing announcement failure or wrong exit code %d", code)
			}
			for _, hint := range []string{"The gateway has stopped", "Restart with a fresh Tailscale auth key"} {
				if !strings.Contains(stderr.String(), hint) {
					t.Errorf("missing failure guidance %q", hint)
				}
			}
			if listener.accepted || !listener.closed || !node.closed {
				t.Errorf("Accept called = %t, listener closed = %t, node closed = %t", listener.accepted, listener.closed, node.closed)
			}
		})
	}
}

func TestTailscaleRecoveryAfterWorkstationListenerLoss(t *testing.T) {
	requireInboundAccess(t)
	node := &tailscaleAccess{join: unexpectedJoin, key: tailscaleAuthKey(rand.Text())}
	if !strings.Contains(node.recovery(), "waits for inbound access") {
		t.Error("expected guidance for delayed enrollment")
	}
	node.key = ""
	_, node.cancel = context.WithCancel(t.Context())
	node.done = make(chan struct{})
	close(node.done)
	inbound := inboundAccess{server: &stoppedListener{}, tailscale: node}
	inbound.close()
	if !strings.Contains(inbound.tailscale.recovery(), restartTailscale) {
		t.Error("missing restart hint on later unsuccessful reload")
	}
	if inbound.tailscale.start(&stoppedListener{}, io.Discard) != nil {
		t.Error("must not retry enrollment after closing Tailscale access")
	}
	defer inbound.close()
	var stderr bytes.Buffer
	if err := inbound.load(tailscaleAccessFile(t), allowAccess{}, io.Discard, &stderr); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr.String(), restartTailscale) {
		t.Error("missing restart hint when only the workstation listener reopens")
	}
}

func TestTailnetListenerFailureKeepsWorkstationListener(t *testing.T) {
	requireInboundAccess(t)
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	// A closed listener returns a permanent Accept error on the first call.
	ln.Close()
	join := func(context.Context, tailscaleAuthKey, uint16) (tailnetEndpoint, error) {
		return tailnetEndpoint{listener: ln, node: ln, address: ln.Addr().(*net.TCPAddr).AddrPort()}, nil
	}
	inbound := inboundAccess{tailscale: &tailscaleAccess{join: join, key: tailscaleAuthKey(rand.Text())}}
	defer inbound.close()
	var stderr bytes.Buffer
	if err := inbound.load(tailscaleAccessFile(t), allowAccess{}, io.Discard, &stderr); err != nil {
		t.Fatal(err)
	}
	select {
	case announcement := <-inbound.announcement:
		close(announcement.published)
	case <-time.After(3 * time.Second):
		t.Fatal("missing Tailscale announcement")
	}
	select {
	case <-inbound.tailscale.done:
	case <-time.After(3 * time.Second):
		t.Fatal("tailnet listener still running after Accept failed")
	}
	if !strings.Contains(stderr.String(), restartTailscale) {
		t.Error("missing restart hint after tailnet listener failure")
	}
	conn, err := net.DialTimeout("tcp", inbound.server.Address().String(), time.Second)
	if err != nil {
		t.Fatal("tailnet listener failure stopped the workstation listener")
	}
	conn.Close()
}

func TestTailscaleFailureGuidanceIsPrivate(t *testing.T) {
	private := rand.Text()
	for _, tc := range []struct {
		err  error
		want string
	}{
		{errTailscaleStorage, "/dev/shm"},
		{errTailscaleListen, "port"},
		{fmt.Errorf("%s: %w", private, context.DeadlineExceeded), "timed out"},
		{errors.New(private), "enrollment failed"},
		{nil, "listener stopped"},
	} {
		message := tailscaleFailure(tc.err)
		if strings.Contains(message, private) || !strings.Contains(message, tc.want) {
			t.Errorf("expected safe advice about %q", tc.want)
		}
	}
}

func TestWorkstationListenerFailureDoesNotWaitForTailscaleCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		workstation := &stoppedListener{done: make(chan struct{})}
		close(workstation.done)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		stalled := &tailscaleAccess{cancel: cancel, done: make(chan struct{})}
		inbound := inboundAccess{server: workstation, tailscale: stalled}
		start := time.Now()
		inbound.retireStopped(io.Discard, inbound.retryHint())
		if time.Since(start) != 0 || !workstation.closed || ctx.Err() == nil {
			t.Error("listener loss must close access without waiting for library cleanup")
		}
		close(stalled.done)
		inbound.close()
	})
}

func TestTailscaleHelpExplainsInputAndAnnouncementFailure(t *testing.T) {
	var out bytes.Buffer
	if run([]string{"--help"}, &out, io.Discard) != 0 {
		t.Fatal("gateway help failed")
	}
	text := strings.Join(strings.Fields(out.String()), " ")
	for _, rule := range []string{
		"printable ASCII without spaces", "LF only", "4096 bytes", "10 seconds",
		"tailnet listener. On Unix, a closed pipe can instead terminate the gateway with SIGPIPE.",
	} {
		if !strings.Contains(text, rule) {
			t.Errorf("missing Tailscale guidance %q", rule)
		}
	}
}
