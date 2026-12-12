package e2e

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The tests in this file run the gateway program, prompt-jail-gateway, the
// way a container does: they start it, reach it over real sockets on the
// loopback address, and stop it. The audit test makes a connection attempt
// in a loopback-only network. The other tests use DNS and refused names.
// Tests in internal/gateway check forwarding against local fake hosts.

// patience is how long a test waits for the gateway program.
const patience = 10 * time.Second

// gatewayProgram runs prompt-jail-gateway with a command line on which it
// must end by itself, and returns what it printed. A gateway that starts to
// listen instead would run for ever; the test stops it after a while and
// fails.
func gatewayProgram(t *testing.T, args ...string) invocation {
	t.Helper()
	return gatewayProgramFrom(t, releaseBuild, args...)
}

func gatewayProgramFrom(t *testing.T, build string, args ...string) invocation {
	t.Helper()
	if err := watchSources(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	var stdout, stderr strings.Builder
	cmd := exec.CommandContext(ctx, filepath.Join(build, fileName("prompt-jail-gateway")), args...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("prompt-jail-gateway %q did not end within %v; it printed %q", args, patience, stdout.String())
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("run prompt-jail-gateway %q: %v", args, err)
	}
	return invocation{stdout: stdout.String(), stderr: stderr.String(), exitCode: cmd.ProcessState.ExitCode()}
}

// runningGateway is a gateway program that listens.
type runningGateway struct {
	process *exec.Cmd
	// firstLine is the first line the program printed.
	firstLine string
	// endpoints indexes announced listener addresses by service.
	endpoints map[string]string
	targets   map[string]string
	stderr    *strings.Builder
	// rest reads what the program prints after that.
	rest       *bufio.Reader
	stderrPath string
}

// startGateway starts prompt-jail-gateway on the loopback address, on ports
// the system chooses, with the given host names on its allow-list. A nil
// allow-list starts it without the option. The test stops it.
func startGateway(t *testing.T, allowed []string, options ...string) *runningGateway {
	t.Helper()
	return startGatewayWith(t, gatewayLaunch{address: "127.0.0.1", allowed: allowed}, options...)
}

func startGatewayWithAccess(t *testing.T, allowed []string, waitAccess bool, extra ...string) *runningGateway {
	t.Helper()
	stderr, err := os.Create(filepath.Join(t.TempDir(), "gateway.stderr"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stderr.Close() })
	g := startGatewayWith(t, gatewayLaunch{address: "127.0.0.1", allowed: allowed, waitAccess: waitAccess, stderr: stderr}, extra...)
	g.stderrPath = stderr.Name()
	return g
}

type gatewayLaunch struct {
	waitAccess bool
	address    string
	allowed    []string
	stderr     *os.File
}

func startGatewayWith(t *testing.T, launch gatewayLaunch, options ...string) *runningGateway {
	t.Helper()
	if err := watchSources(); err != nil {
		t.Fatal(err)
	}
	args := []string{"--listen", launch.address, "--dns-port", "0", "--tls-port", "0", "--http-port", "0"}
	args = append(args, options...)
	if launch.allowed != nil {
		file := filepath.Join(t.TempDir(), "allow-list")
		if err := os.WriteFile(file, []byte(strings.Join(launch.allowed, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		args = append(args, "--allow-list", file)
	}
	process := exec.Command(filepath.Join(releaseBuild, fileName("prompt-jail-gateway")), args...)
	stdout, err := process.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	if launch.stderr != nil {
		process.Stderr = launch.stderr
	} else {
		process.Stderr = &stderr
	}
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		process.Process.Kill()
		process.Wait()
		// Wait for the process to finish copying stderr before reading it.
		if t.Failed() && stderr.Len() != 0 {
			t.Logf("gateway stderr: %s", stderr.String())
		}
	})

	g := &runningGateway{
		process: process, endpoints: make(map[string]string), targets: make(map[string]string),
		rest: bufio.NewReader(stdout), stderr: &stderr,
	}
	started := make(chan error, 1)
	go func() {
		line, err := g.rest.ReadString('\n')
		g.firstLine = line
		for err == nil && (g.endpoints["DNS"] == "" || g.endpoints["TLS"] == "" || g.endpoints["HTTP"] == "" || launch.waitAccess && g.endpoints["access"] == "") {
			if line, err = g.rest.ReadString('\n'); err == nil {
				description, announcement := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "Listening for ")
				service, where, found := strings.Cut(description, " on ")
				address, target, _ := strings.Cut(where, " -> ")
				if !announcement || !found || service == "" || address == "" {
					started <- fmt.Errorf("unexpected line %q", line)
					return
				}
				g.endpoints[service] = address
				g.targets[address] = target
			}
		}
		started <- err
	}()
	select {
	case err := <-started:
		if err != nil {
			t.Fatalf("the gateway did not start: %v", err)
		}
	case <-time.After(patience):
		t.Fatal("the gateway did not say where it listens")
	}
	return g
}

func TestGatewayProgramAnnouncesDedicatedDestinations(t *testing.T) {
	// Reserve a separate loopback address for the fixed-port example so
	// gateway tests on the primary loopback address cannot claim its ports.
	const address = "127.0.0.2"
	probe, err := net.Listen("tcp", address+":0")
	if errors.Is(err, syscall.EADDRNOTAVAIL) {
		t.Skipf("the system does not provide %s: %v", address, err)
	}
	if err != nil {
		t.Fatal(err)
	}
	probe.Close()
	g := startGatewayWith(t, gatewayLaunch{address: address},
		"--forward", "15432=db.example:5432",
		"--workstation-service", "model=192.0.2.7:11434",
	)
	for service, want := range map[string]string{
		"TCP forward":         "db.example:5432",
		"workstation service": "model.workstation.internal:11434 at 192.0.2.7:11434",
	} {
		if got := g.targets[g.endpoints[service]]; got != want {
			t.Errorf("%s target = %q, want %q", service, got, want)
		}
	}
}

func TestGatewayProgramRefusesANamedPipeForAuditEvents(t *testing.T) {
	mkfifo, err := exec.LookPath("mkfifo")
	if errors.Is(err, exec.ErrNotFound) {
		t.Skip("the system cannot create a named pipe with mkfifo")
	}
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "events")
	if output, err := exec.Command(mkfifo, path).CombinedOutput(); err != nil {
		t.Fatalf("create named pipe: %v: %s", err, output)
	}
	got := gatewayProgram(t, "--listen", "127.0.0.1", "--network-mode", "full", "--audit-events", path)
	if got.exitCode != 1 || !strings.Contains(got.stderr, "use a regular file for outbound audit events") {
		t.Errorf("startup with the named pipe = %v, want exit 1 and a regular-file diagnostic", got)
	}
}

func TestGatewayProgramRejectsReservedWorkstationNamesInAnAllowList(t *testing.T) {
	file := filepath.Join(t.TempDir(), "allow-list")
	if err := os.WriteFile(file, []byte("example.com\nModel.Workstation.Internal.\nworkstation.internal\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := gatewayProgram(t, "--listen", "127.0.0.1", "--allow-list", file)
	if got.exitCode != 1 ||
		!strings.Contains(got.stderr, `line 2: "Model.Workstation.Internal." is reserved for workstation services: replace this entry with a workstation service grant`) ||
		!strings.Contains(got.stderr, `line 3: "workstation.internal" is reserved for workstation services: replace this entry with a workstation service grant`) {
		t.Errorf("startup with the reserved names = %v, want exit 1 and a workstation service remedy for both invalid lines", got)
	}
}

func TestGatewayProgramRefusesLoopbackForwardTargets(t *testing.T) {
	for _, host := range []string{"localhost", "db.localhost"} {
		args := []string{"--listen", "127.0.0.1", "--forward", "15432=" + host + ":5432"}
		got := gatewayProgram(t, args...)
		want := fmt.Sprintf("prompt-jail-gateway: TCP forward host %q points to loopback: use a host name outside the gateway\n", host)
		if got.exitCode != 1 || got.stderr != want {
			t.Errorf("prompt-jail-gateway %q = %v, want exit 1 and %q", args, got, want)
		}
	}
}

// diagnostics reads a snapshot of stderr while the gateway runs.
func (g *runningGateway) diagnostics(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(g.stderrPath)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// resolver returns a resolver that asks the gateway, as the resolver of a
// program in the agent container does.
func (g *runningGateway) resolver() *net.Resolver {
	return &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, network, g.endpoints["DNS"])
		},
	}
}

// connect opens a connection to a service of the gateway. The test closes it.
func (g *runningGateway) connect(t *testing.T, service string) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", g.endpoints[service], patience)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(patience)); err != nil {
		t.Fatal(err)
	}
	return conn
}

func TestGatewayProgramSaysWhatItAllowsAndWhereItListens(t *testing.T) {
	g := startGateway(t, []string{"allowed.example", "second.example"})

	if want := "Allowing 2 host names.\n"; g.firstLine != want {
		t.Errorf("first line = %q, want %q", g.firstLine, want)
	}
	for _, service := range []string{"DNS", "TLS", "HTTP"} {
		if address := g.endpoints[service]; !strings.HasPrefix(address, "127.0.0.1:") || strings.HasSuffix(address, ":0") {
			t.Errorf("the gateway listens for %s on %q, want a port on 127.0.0.1", service, address)
		}
	}
}

func TestGatewayProgramUsesTheConfiguredNetworkMode(t *testing.T) {
	const host = "allowed.example"
	t.Run("none", func(t *testing.T) {
		g := startGateway(t, []string{host}, "--network-mode", "none")
		ctx, cancel := context.WithTimeout(t.Context(), patience)
		defer cancel()
		if _, err := g.resolver().LookupHost(ctx, host+"."); err == nil {
			t.Fatal("none mode resolved a name on the allow-list")
		} else if dns, ok := errors.AsType[*net.DNSError](err); !ok || !dns.IsNotFound {
			t.Fatalf("lookup = %v, want NXDOMAIN", err)
		}
	})
	t.Run("full", func(t *testing.T) {
		g := startGateway(t, nil, "--network-mode", "full", "--audit-events", filepath.Join(t.TempDir(), "egress.jsonl"))
		ctx, cancel := context.WithTimeout(t.Context(), patience)
		defer cancel()
		addresses, err := g.resolver().LookupHost(ctx, host+".")
		if err != nil || !slices.Equal(addresses, []string{"127.0.0.1"}) {
			t.Fatalf("full mode resolved an unlisted name to %v, %v, want the gateway address", addresses, err)
		}
	})
}

// The first acceptance criterion of issue #9, on the program: a name that is
// not allowed gets a negative answer. That no query leaves the gateway for
// it is shown in internal/gateway, where a test sees all that the gateway
// reaches out for.
func TestGatewayProgramAnswersDNSQueriesFromItsAllowList(t *testing.T) {
	g := startGateway(t, []string{"allowed.example"})
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()

	found, err := g.resolver().LookupHost(ctx, "allowed.example")
	if err != nil || len(found) != 1 || found[0] != "127.0.0.1" {
		t.Errorf("lookup of an allowed name = %v, %v, want the gateway's address 127.0.0.1", found, err)
	}

	_, err = g.resolver().LookupHost(ctx, "refused.example")
	var dnsError *net.DNSError
	if !errors.As(err, &dnsError) || !dnsError.IsNotFound {
		t.Errorf("lookup of a name that is not allowed = %v, want a name that does not exist", err)
	}
}

// A sandbox with nothing installed has a gateway that allows nothing.
func TestGatewayProgramWithoutAnAllowListAllowsNothing(t *testing.T) {
	g := startGateway(t, nil)
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()

	_, err := g.resolver().LookupHost(ctx, "example.com")

	var dnsError *net.DNSError
	if !errors.As(err, &dnsError) || !dnsError.IsNotFound {
		t.Errorf("lookup = %v, want a name that does not exist", err)
	}
	if want := "Allowing 0 host names.\n"; g.firstLine != want {
		t.Errorf("first line = %q, want %q", g.firstLine, want)
	}
}

// The second acceptance criterion of issue #9, on the program.
func TestGatewayProgramRefusesAHandshakeNamingAHostThatIsNotAllowed(t *testing.T) {
	g := startGateway(t, []string{"allowed.example"})
	session := tls.Client(g.connect(t, "TLS"), &tls.Config{ServerName: "refused.example"})

	err := session.Handshake()

	if want := "remote error: tls: unrecognized name"; err == nil || err.Error() != want {
		t.Errorf("handshake = %v, want %q", err, want)
	}
}

func TestGatewayProgramRefusesAnHTTPRequestNamingAHostThatIsNotAllowed(t *testing.T) {
	g := startGateway(t, []string{"allowed.example"})
	conn := g.connect(t, "HTTP")

	if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: refused.example\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	answer, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer answer.Body.Close()
	body, err := io.ReadAll(answer.Body)
	if err != nil {
		t.Fatal(err)
	}

	if want := `prompt-jail: the host "refused.example" is not on the allow-list of this sandbox.` + "\n"; answer.StatusCode != http.StatusForbidden || string(body) != want {
		t.Errorf("response = %d %q, want 403 %q", answer.StatusCode, body, want)
	}
}

// A container runtime stops a container with the signal SIGTERM.
func TestGatewayProgramStopsWhenItsContainerIsStopped(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no signals to send; the gateway runs in Linux containers")
	}
	g := startGateway(t, nil)
	stopGatewayProgram(t, g)
	if _, err := net.DialTimeout("tcp", g.endpoints["TLS"], time.Second); err == nil {
		t.Error("the gateway still accepts connections after it stopped")
	}
}

func stopGatewayProgram(t *testing.T, g *runningGateway) {
	t.Helper()
	if err := g.process.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() {
		// Wait needs the output read to its end first.
		if _, err := io.Copy(io.Discard, g.rest); err != nil {
			ended <- err
			return
		}
		ended <- g.process.Wait()
	}()

	select {
	case err := <-ended:
		if err != nil {
			t.Errorf("the gateway ended with %v, want exit code 0", err)
		}
	case <-time.After(patience):
		t.Fatalf("the gateway still runs %v after the signal", patience)
	}
}

func TestGatewayProgramStartsFullModeWithTheDefaultAuditWriter(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the gateway runs in Linux containers and the test stops it with SIGTERM")
	}
	g := startGateway(t, nil, "--network-mode", "full")
	if !strings.HasPrefix(g.firstLine, "Network mode full allows public destinations by host name") {
		t.Errorf("startup line = %q, want full mode", g.firstLine)
	}
	stopGatewayProgram(t, g)
	if got := g.stderr.String(); got != "" {
		t.Errorf("stderr without outbound attempts = %q, want no audit events", got)
	}
}

func requireLoopbackNetwork(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the audit test requires a loopback-only Linux network namespace")
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp != 0 && iface.Flags&net.FlagLoopback == 0 {
			t.Skip("the audit test requires a loopback-only Linux network namespace")
		}
	}
}

func TestGatewayProgramAuditsFullModeAttemptsToStderrByDefault(t *testing.T) {
	requireLoopbackNetwork(t)
	g := startGatewayWith(t, gatewayLaunch{address: "127.0.0.2"}, "--network-mode", "full",
		"--workstation-service", "model=192.0.2.7:11434")
	conn := g.connect(t, "workstation service")
	// The gateway records the attempt before dialing the unreachable
	// documentation address. A closed connection confirms it tried.
	if _, err := io.Copy(io.Discard, conn); err != nil {
		t.Fatal(err)
	}
	stopGatewayProgram(t, g)

	var event struct {
		Event string
		Host  string
		At    time.Time
	}
	if err := json.Unmarshal([]byte(g.stderr.String()), &event); err != nil {
		t.Fatalf("audit event on stderr = %q: %v", g.stderr.String(), err)
	}
	if event.Event != "egress" || event.Host != "model.workstation.internal" || event.At.IsZero() {
		t.Errorf("audit event = %+v, want a timestamped outbound attempt for the workstation service", event)
	}
}

// The third acceptance criterion of issue #9, seen from the build: the
// gateway never terminates TLS, and the code that answers DNS queries and
// forwards connections has nothing to do it with. No package it is built
// from implements TLS or handles certificates. The check is on the package,
// not on the program: a later part of the gateway that opens TLS connections
// of its own, such as the credential broker, lives outside it.
func TestGatewayPackageIsBuiltWithoutATLSImplementation(t *testing.T) {
	if err := watchSources(); err != nil {
		t.Fatal(err)
	}
	const gatewayPackage = "github.com/grauzone-labs/prompt-jail/internal/gateway"
	cmd := exec.Command("go", "list", "-deps", gatewayPackage)
	cmd.Dir = repositoryRoot
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}
	packages := strings.Fields(string(out))

	if !slices.Contains(packages, gatewayPackage) || !slices.Contains(packages, "net") {
		t.Fatalf("go list does not name the packages the gateway is built from:\n%s", out)
	}
	for _, forbidden := range []string{"crypto/tls", "crypto/x509", "net/http"} {
		if slices.Contains(packages, forbidden) {
			t.Errorf("the gateway package is built from %s; it must hold no code that could terminate TLS", forbidden)
		}
	}
}

func TestGatewayProgramShowsHelpWithExamples(t *testing.T) {
	help := gatewayProgram(t, "--help")

	if help.exitCode != 0 || help.stderr != "" {
		t.Fatalf("--help = %v, want help on stdout and exit code 0", help)
	}
	for _, want := range []string{
		"Usage:\n  prompt-jail-gateway --listen <address> [options]\n",
		"Examples:\n",
		"  prompt-jail-gateway --listen 10.89.0.2 --allow-list /etc/allow-list\n",
		"No command of prompt-jail starts the gateway yet",
		"--network-mode mode ",
		"--forward entry ",
		"--workstation-service entry ",
		"--audit-events file ",
		"Inbound access is unavailable on Windows.",
		"--listen sets the egress addresses",
		"The listen field sets the workstation listener's IP address and port.",
		"Use a different IP address from every --listen address.",
		"--access-config /run/prompt-jail/access.json",
		"SIGTERM",
		"--allow-list bin/allow-list.txt",
		"  prompt-jail-gateway --listen 127.0.0.1 --dns-port 0 --tls-port 0 --http-port 0\n",
		"      --listen address ",
		"      --allow-list file ",
		"      --dns-port port ",
		"(default 53)", "(default 443)", "(default 80)",
		"Exit codes:\n",
	} {
		if !strings.Contains(help.stdout, want) {
			t.Errorf("--help does not contain %q:\n%s", want, help.stdout)
		}
	}
	if short := gatewayProgram(t, "-h"); short != help {
		t.Errorf("-h = %v, want what --help printed", short)
	}
	for number, line := range strings.Split(help.stdout, "\n") {
		if len(line) > 80 {
			t.Errorf("line %d of the help is %d characters wide, want at most 80: %q", number+1, len(line), line)
		}
	}
}

// The gateway is released with prompt-jail and carries the same version.
func TestGatewayProgramHasTheVersionOfPromptJail(t *testing.T) {
	got := gatewayProgram(t, "--version")

	if want := (invocation{stdout: "prompt-jail-gateway " + releaseVersion + "\n"}); got != want {
		t.Errorf("--version = %v, want %v", got, want)
	}
	if cli := promptJail(t, "--version"); cli.stdout != "prompt-jail "+releaseVersion+"\n" {
		t.Errorf("prompt-jail --version = %v, want the same version %s", cli, releaseVersion)
	}
}

func TestGatewayProgramEscapesTheBuildVersion(t *testing.T) {
	got := gatewayProgramFrom(t, hostileBuild, "--version")
	want := invocation{stdout: `prompt-jail-gateway v9\x1b[31m\u202e\u0085\x7f` + "\n"}
	if got != want {
		t.Errorf("--version = %v, want %v", got, want)
	}
}

func TestGatewayProgramRefusesACommandLineItDoesNotUnderstand(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"no address", nil, `option --listen is missing: give the address on which the gateway listens, such as 127.0.0.1 on your workstation`},
		{"an unknown option", []string{"--listen", "127.0.0.1", "--colour"}, `unknown option "--colour"`},
		{"an unknown letter", []string{"-x"}, `unknown option "-x"`},
		{"an option without its value", []string{"--listen"}, `option --listen needs a value`},
		{"an address with a port", []string{"--listen", "127.0.0.1:53"}, `invalid value "127.0.0.1:53" for option --listen: use an address such as 127.0.0.1 or ::1, without brackets or a port`},
		{"an address in brackets", []string{"--listen", "[::1]"}, `invalid value "[::1]" for option --listen: use an address such as 127.0.0.1 or ::1, without brackets or a port`},
		{"a host name as address", []string{"--listen", "localhost"}, `invalid value "localhost" for option --listen: use an address such as 127.0.0.1 or ::1, without brackets or a port`},
		{"an address that stands for every address", []string{"--listen", "0.0.0.0"}, `invalid value "0.0.0.0" for option --listen: this address stands for every address of a machine; use one address that this machine has, such as 127.0.0.1, because the gateway answers DNS queries with the address it listens on`},
		{"an address that stands for a group", []string{"--listen", "224.0.0.1"}, `invalid value "224.0.0.1" for option --listen: this address stands for a group of machines; use one address that this machine has, such as 127.0.0.1`},
		{"an IPv6 address with a zone", []string{"--listen", "fe80::1%\x1b[31m", "--dns-port", "0", "--tls-port", "0", "--http-port", "0"}, `invalid value "fe80::1%\x1b[31m" for option --listen: use an address without an IPv6 zone, because DNS answers carry only the address`},
		{"an address given twice", []string{"--listen", "127.0.0.1", "--listen", "127.0.0.1"}, `invalid value "127.0.0.1" for option --listen: the option names this address twice`},
		{"an address given twice in different forms", []string{"--listen", "::ffff:127.0.0.1", "--listen", "127.0.0.1", "--dns-port", "0", "--tls-port", "0", "--http-port", "0"}, `invalid value "127.0.0.1" for option --listen: the option names this address twice`},
		{"an allow-list without a path", []string{"--listen", "127.0.0.1", "--allow-list", ""}, `option --allow-list has an empty value: give the path of the file, or leave the option out to grant no host names`},
		{"an unknown network mode", []string{"--listen", "127.0.0.1", "--network-mode", "open"}, `unknown network mode "open": use allowlist, none or full`},
		{"forwarding without a dedicated port", []string{"--listen", "127.0.0.1", "--forward", "db.example:5432"}, `invalid --forward value "db.example:5432": use gateway-port=host:port, such as 15432=db.example:5432`},
		{"a workstation service without a port", []string{"--listen", "127.0.0.1", "--workstation-service", "model=192.0.2.7"}, `invalid --workstation-service value "model=192.0.2.7": use name=address:port, such as model=192.0.2.7:11434`},
		{"a port that is none", []string{"--listen", "127.0.0.1", "--dns-port", "70000"}, `invalid value "70000" for option --dns-port: use a port number from 0 to 65535`},
		{"an argument", []string{"--listen", "127.0.0.1", "start"}, `unexpected argument "start": prompt-jail-gateway takes options only`},
		{"an escape sequence", []string{"--\x1b[31m"}, `unknown option "--\x1b[31m"`},
		{"an on/off option with another value", []string{"--help=maybe"}, `invalid value "maybe" for option --help: use "true" or "false"`},
		{"two services on one port", []string{"--listen", "127.0.0.1", "--dns-port", "1053", "--tls-port", "1053"}, `options --dns-port and --tls-port name the same port 1053: each service needs a port of its own`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := gatewayProgram(t, tc.args...)

			want := invocation{
				stderr:   "prompt-jail-gateway: " + tc.want + "\n" + `Run "prompt-jail-gateway --help" for usage.` + "\n",
				exitCode: 2,
			}
			if got != want {
				t.Errorf("prompt-jail-gateway %q = %v, want %v", tc.args, got, want)
			}
		})
	}
}

func TestGatewayProgramRefusesAccessConfigurationOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("checks the Windows-only refusal of --access-config")
	}
	got := gatewayProgram(t, "--listen", "127.0.0.1", "--access-config", "access.json")
	want := invocation{
		stderr:   "prompt-jail-gateway: inbound access is unavailable on Windows. Omit --access-config to run egress\n" + `Run "prompt-jail-gateway --help" for usage.` + "\n",
		exitCode: 2,
	}
	if got != want {
		t.Errorf("--access-config on Windows = %v, want %v", got, want)
	}
}

func TestGatewayProgramThatCannotStartSaysWhy(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the messages hold the words of the system, which this test knows for Linux")
	}
	dir := t.TempDir()
	invalid := filepath.Join(dir, "invalid")
	if err := os.WriteFile(invalid, []byte("api.example.com\n*.example.com\nexam\x1b[31mple.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing")
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	_, takenPort, _ := net.SplitHostPort(taken.Addr().String())

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{
			"an allow-list with lines that are no host names",
			[]string{"--listen", "127.0.0.1", "--allow-list", invalid},
			fmt.Sprintf("the allow-list %q is not valid:\n", invalid) +
				`line 2: "*.example.com" has a "*"; the allow-list holds whole host names, without wildcards` + "\n" +
				`line 3: "exam\x1b[31mple.com" has a character that a host name cannot have: a host name is made of the letters a to z, digits, hyphens and dots`,
		},
		{
			"an allow-list that is not there",
			[]string{"--listen", "127.0.0.1", "--allow-list", missing},
			fmt.Sprintf("cannot read the allow-list %q: no such file or directory", missing),
		},
		{
			"a folder as the allow-list",
			[]string{"--listen", "127.0.0.1", "--allow-list", dir},
			fmt.Sprintf("cannot read the allow-list %q: is a directory", dir),
		},
		{
			"a port that is taken",
			[]string{"--listen", "127.0.0.1", "--dns-port", "0", "--tls-port", takenPort, "--http-port", "0"},
			fmt.Sprintf("cannot listen for TLS on 127.0.0.1:%s: address already in use\n", takenPort) +
				"Another program uses this port. Stop it, or choose another port with --dns-port, --tls-port or --http-port.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := gatewayProgram(t, tc.args...)

			want := invocation{stderr: "prompt-jail-gateway: " + tc.want + "\n", exitCode: 1}
			if got != want {
				t.Errorf("prompt-jail-gateway %q = %v, want %v", tc.args, got, want)
			}
		})
	}
}

// A text that cannot be written is a failure, as it is in prompt-jail: a
// script must not take an empty help or version for a result.
func TestGatewayProgramFailsWhenItsOutputCannotBeWritten(t *testing.T) {
	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Skipf("this system has no device that refuses every write: %v", err)
	}
	defer full.Close()

	for _, option := range []string{"--help", "--version"} {
		if err := watchSources(); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), patience)
		defer cancel()
		var stderr strings.Builder
		cmd := exec.CommandContext(ctx, filepath.Join(releaseBuild, fileName("prompt-jail-gateway")), option)
		cmd.Stdout = full
		cmd.Stderr = &stderr
		cmd.Run()

		if code := cmd.ProcessState.ExitCode(); code != 1 || !strings.HasPrefix(stderr.String(), "prompt-jail-gateway: write ") {
			t.Errorf("%s with a full output: exit code %d and %q on stderr, want 1 and the write error", option, code, stderr.String())
		}
	}
}
