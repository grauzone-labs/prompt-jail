// Command prompt-jail-gateway is the gateway of a sandbox: the program that
// runs in the gateway container, beside the agent container, as the agent
// container's only network peer.
//
// It is a program of its own, not a command of prompt-jail: it runs for as
// long as the sandbox does, and people do not start it by hand except to try
// it out. Packages gateway and access describe egress and inbound access.
package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"os/signal"
	"runtime"
	"slices"
	"strconv"
	"syscall"

	"github.com/spf13/pflag"

	"github.com/grauzone-labs/prompt-jail/internal/commandline"
	"github.com/grauzone-labs/prompt-jail/internal/gateway"
	"github.com/grauzone-labs/prompt-jail/internal/terminal"
	"github.com/grauzone-labs/prompt-jail/internal/version"
)

const stoppedMessage = "The gateway has stopped and forwards nothing."

// help is the help of the program, in the order of the help of prompt-jail.
// The one %s stands for the list of options.
const help = `prompt-jail-gateway controls the agent container's outbound traffic (egress)
by host name. It can also provide inbound access from the workstation to
tool web interfaces and user-facing SSH.

This is an early version. No command of prompt-jail starts the gateway yet,
so today you start it by hand, to try it out. Later versions of prompt-jail
start it in a container beside the agent container.

What the gateway does:

  - It answers the DNS queries of the agent container, with which programs
    ask for the address of a host name. For a permitted host name it answers
    with its own address. For other names it answers that the name does not
    exist. It answers client DNS queries locally. It looks up destination
    names when opening outbound connections.
  - It forwards a TLS connection (HTTPS, for example) to port 443 of the host
    that the connection names when it begins, and a plain HTTP connection to
    port 80 of the host in its Host header, when the network mode permits it.
  - It uses a dedicated port for each configured TCP forward and workstation
    service. Each port forwards to one destination.
  - It passes outbound TLS traffic on unchanged. It has no private key
    or certificate for decrypting that traffic.
  - In allowlist and full modes, --access-config serves tool web interfaces
    and can relay user-facing SSH on one HTTP port.
    Inbound access is unavailable on Windows.
    Use a private JSON file with mode 0600. If the file is missing or
    invalid at startup, egress keeps running with inbound access closed.
    Send SIGHUP to retry or reload the access policy. A rejected update
    leaves the previous policy in effect. Keep reading stdout and stderr.
    With --access-config, writes to either stream have a one-second limit
    starting with the egress announcements. If those announcements fail,
    the gateway exits with code 1. See "Inbound access" in the README.

  - On Linux, --tailscale adds a private tailnet listener on the same
    access port. It requires --access-config and a gateway built with
    -tags ts_omit_logtail,ts_omit_portmapper. Pipe one Tailscale auth key
    to stdin and close the pipe within 10 seconds. Use printable ASCII
    without spaces, up to 4096 bytes including an optional final newline
    (LF only). Never pass the key as an argument. Network mode none keeps
    both listeners closed and skips the key and the access file.
    If the gateway cannot print the Tailscale address, port and device
    name, it exits with code 1 before serving the tailnet listener.
    On Unix, a closed pipe can instead terminate the gateway with SIGPIPE.
    See "Tailscale access" in the README for setup and connection examples.

Write the allow-list in a text file with one host name per line, such as
api.example.com. A name allows that host alone, not the hosts below it:
example.com does not allow www.example.com. Upper and lower case make no
difference. Empty lines and lines that start with # are skipped. The gateway
reads the file once, when it starts.

Network modes:
  allowlist  Use the allow-list, TCP forwards and workstation services
             (default).
  none       Block outbound access, including TCP forwards and workstation
             services. Keep inbound access closed even with --access-config.
  full       Allow HTTP and TLS to public destinations by host name, plus
             configured TCP forwards and workstation services. Audit each
             permitted outbound attempt. For HTTP or TLS to a non-public
             address, add its name to the --allow-list file. TCP forwards
             use their own ports. TLS still refuses ECH and GREASE ECH.
             Chrome and Chromium need ECH disabled in their policy.
             If audited HTTPS to an unlisted name closes without an alert,
             try plain HTTP to that name to see a destination refusal.

Use --forward once per gateway-port=host:port entry. Connect from the agent
container to host:gateway-port. Use --workstation-service once per
name=address:port grant. Connect to name.workstation.internal on that same
port. Both kinds of dedicated port must differ from the gateway's DNS,
TLS and HTTP ports (53, 443 and 80 by default) and from each other. Dedicated
listeners pass bytes to a fixed target without reading a TLS handshake.
The gateway reserves workstation.internal and its subdomains, along with
host.containers.internal, gateway.containers.internal, host.docker.internal
and gateway.docker.internal. Egress refuses localhost and its subdomains.

At startup the gateway describes its outbound access and where it listens.
With --audit-events, it appends outbound audit events (host names and
timestamps) to a readable, writable file up to 16 MiB. A nonempty file
must end with a newline. Give each gateway its own file. On Unix except
AIX, the gateway requires an exclusive advisory lock. Startup fails if
the file is locked or the filesystem lacks flock support. On AIX and
non-Unix systems, the gateway skips locking.
If an append fails, the gateway waits up to one second to report the error
on stderr before exiting with code 1. Move a full or incomplete file aside
before restarting.

Without that option, full mode writes outbound audit events to stderr and
allowlist writes no events. Keep reading stderr when it carries events.
In that case, each write to stderr, including diagnostics, has a one-second
deadline. If an event write fails or times out, the gateway exits with code 1.
On Unix, a closed pipe can instead terminate the gateway with SIGPIPE.
Stop it with Ctrl+C or SIGTERM.
Without --access-config, SIGHUP ends the process by signal.

Exit codes:
  0  the gateway was stopped
  1  the gateway could not start, or stopped because of an error
  2  the command line was not understood, and nothing ran

Usage:
  prompt-jail-gateway --listen <address> [options]

Examples:
  # Try it on your workstation with host names from bin/allow-list.txt.
  # These ports need no special rights.
  prompt-jail-gateway --listen 127.0.0.1 --allow-list bin/allow-list.txt \
      --dns-port 1053 --tls-port 8443 --http-port 8080

  # Start with an empty allow-list. The gateway refuses every name.
  # Let the system choose the ports.
  prompt-jail-gateway --listen 127.0.0.1 --dns-port 0 --tls-port 0 --http-port 0

  # Block outbound access even with an allow-list loaded.
  prompt-jail-gateway --listen 127.0.0.1 --network-mode none \
      --allow-list bin/allow-list.txt --dns-port 1053 --tls-port 8443 \
      --http-port 8080

  # Allow public destinations and those granted by name in the file.
  prompt-jail-gateway --listen 127.0.0.1 --network-mode full \
      --allow-list bin/allow-list.txt \
      --audit-events bin/egress.jsonl \
      --dns-port 1053 --tls-port 8443 --http-port 8080

  # Send TCP traffic on gateway port 18080 to example.com port 80.
  prompt-jail-gateway --listen 127.0.0.1 --forward 18080=example.com:80 \
      --dns-port 1053 --tls-port 8443 --http-port 8080

  # In a gateway container: allow the host names in a file
  prompt-jail-gateway --listen 10.89.0.2 --allow-list /etc/allow-list

  # In a gateway container: replace 192.0.2.7 with the workstation address.
  prompt-jail-gateway --listen 10.89.0.2 \
      --workstation-service model=192.0.2.7:11434

  # Add inbound access on a separate IP address in a Linux gateway container.
  prompt-jail-gateway --listen 10.89.0.2 --allow-list /etc/allow-list \
      --access-config /run/prompt-jail/access.json

Options:
%s
--listen sets the egress addresses for DNS, TLS, HTTP and dedicated ports.
Give it once for each gateway IP address shared with the agent container
(10.89.0.2 in the container examples). For a local test, use 127.0.0.1.
The gateway returns these addresses in DNS answers for permitted names.

In allowlist and full modes, --access-config enables inbound access.
The listen field sets the workstation listener's IP address and port.
The optional tailnet listener uses the same port on its own address.
Use a different IP address from every --listen address.
Choose a port separate from all egress ports. Keep listen and
agent_container distinct from workstation service destinations.
Inbound requests and user-facing SSH connections do not produce
outbound audit events.
Use a fresh tool host name for a different destination. Removing a route
or rotating the token does not release its name for another destination.

The standard egress ports are 53 for DNS, 443 for TLS and 80 for plain HTTP.
With a port of 0 the system chooses a free one for each address.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// options are what the command line says.
type options struct {
	listen              addresses
	allowList           string
	ports               gateway.Ports
	mode                string
	auditEvents         string
	forwards            []string
	workstationServices []string
	accessConfig        string
}

// run executes the command line in args, without the program name, and
// returns the process exit code.
func run(args []string, stdout, stderr io.Writer) (code int) {
	return runGateway(args, stdout, stderr, os.Stdin, joinTailscale)
}

func runGateway(args []string, stdout, stderr io.Writer, input *os.File, join tailnetOpener) (code int) {
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "prompt-jail-gateway: %s\n", fmt.Sprintf(format, a...))
		return commandline.ExitFailure
	}
	usage := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "prompt-jail-gateway: %s\nRun \"prompt-jail-gateway --help\" for usage.\n", fmt.Sprintf(format, a...))
		return commandline.ExitUsage
	}
	writeOutput := func(format string, a ...any) error {
		_, err := fmt.Fprintf(stdout, format, a...)
		return err
	}
	var panicStatus string
	defer func() {
		// A Go program that panics ends with exit code 2, which here means a
		// command line that was not understood. A panic is a failure.
		if cause := recover(); cause != nil {
			commandline.ReportPanic(stderr, "prompt-jail-gateway", cause, panicStatus)
			code = commandline.ExitFailure
		}
	}()

	o := options{ports: gateway.StandardPorts()}
	flags := pflag.NewFlagSet("prompt-jail-gateway", pflag.ContinueOnError)
	// Errors and help are printed here, in one place, not by pflag.
	flags.SetOutput(io.Discard)
	flags.Usage = func() {}
	flags.SortFlags = false
	// A name in backquotes is the word the help shows for the option's value.
	flags.Var(&o.listen, "listen", "Listen for egress on this local `address` (required)")
	flags.StringVar(&o.allowList, "allow-list", "", "Grant access to the host names in `file`")
	flags.StringVar(&o.mode, "network-mode", string(gateway.ModeAllowList), "Use network `mode`: allowlist, none or full")
	flags.StringArrayVar(&o.forwards, "forward", nil, "Add a TCP forward `entry` (repeatable)")
	flags.StringArrayVar(&o.workstationServices, "workstation-service", nil, "Add a workstation service `entry` (repeatable)")
	flags.StringVar(&o.auditEvents, "audit-events", "", "Append outbound audit events to `file`")
	flags.StringVar(&o.accessConfig, "access-config", "", "Read access configuration from a private `file`")
	tailscale := flags.Bool("tailscale", false, "Serve inbound access on the tailnet using a Tailscale auth key piped to stdin")
	flags.Var((*port)(&o.ports.DNS), "dns-port", "Answer DNS queries on `port`")
	flags.Var((*port)(&o.ports.TLS), "tls-port", "Accept TLS connections on `port`")
	flags.Var((*port)(&o.ports.HTTP), "http-port", "Accept plain HTTP connections on `port`")
	showVersion := flags.Bool("version", false, "Show the version of prompt-jail-gateway")
	showHelp := flags.BoolP("help", "h", false, "Show this help")

	if err := flags.Parse(args); err != nil {
		if invalid, ok := errors.AsType[*pflag.InvalidValueError](err); ok && invalid.GetFlag().Name == "tailscale" {
			return usage("--tailscale is a switch. Pipe the Tailscale auth key to stdin")
		}
		if message, known := commandline.OptionProblem(err); known {
			return usage("%s", message)
		}
		return usage("%q", err.Error())
	}
	switch {
	case *showHelp:
		if err := writeOutput(help, flags.FlagUsagesWrapped(80)); err != nil {
			return fail("%v", err)
		}
		return commandline.ExitOK
	case *showVersion:
		if err := writeOutput("prompt-jail-gateway %s\n", terminal.Line(version.String())); err != nil {
			return fail("%v", err)
		}
		return commandline.ExitOK
	case flags.NArg() > 0 && *tailscale:
		return usage("unexpected argument with --tailscale. Pipe the Tailscale auth key to stdin")
	case flags.NArg() > 0:
		return usage("unexpected argument %q: prompt-jail-gateway takes options only", flags.Arg(0))
	case *tailscale && o.accessConfig == "":
		return usage("option --tailscale requires --access-config")
	case runtime.GOOS == "windows" && flags.Changed("access-config"):
		return usage("inbound access is unavailable on Windows. Omit --access-config to run egress")
	case len(o.listen) == 0:
		return usage("option --listen is missing: give the address on which the gateway listens, such as 127.0.0.1 on your workstation")
	case flags.Changed("allow-list") && o.allowList == "":
		return usage("option --allow-list has an empty value: give the path of the file, or leave the option out to grant no host names")
	case o.mode == "":
		return usage("option --network-mode has an empty value: use allowlist, none or full")
	case flags.Changed("audit-events") && o.auditEvents == "":
		return usage("option --audit-events has an empty value: give the path of a file")
	case flags.Changed("access-config") && o.accessConfig == "":
		return usage("option --access-config has an empty value: give the path of the private configuration file or leave the option out")
	}
	if first, second, shared := samePort(o.ports); shared != 0 {
		return usage("options %s and %s name the same port %d: each service needs a port of its own", first, second, shared)
	}

	cfg := gateway.Config{Mode: gateway.NetworkMode(o.mode), Addresses: o.listen, Ports: o.ports}
	if err := cfg.Mode.Validate(); err != nil {
		return usage("%v", err)
	}
	for _, value := range o.forwards {
		entry, err := parseTCPForward(value)
		if err != nil {
			return usage("%v", err)
		}
		cfg.TCPForwards = append(cfg.TCPForwards, entry)
	}
	for _, value := range o.workstationServices {
		service, err := parseWorkstationService(value)
		if err != nil {
			return usage("%v", err)
		}
		cfg.WorkstationServices = append(cfg.WorkstationServices, service)
	}
	allowList, err := readAllowList(o.allowList)
	if err != nil {
		return fail("%v", err)
	}
	cfg.AllowList = allowList
	var inbound inboundAccess
	if *tailscale && cfg.Mode != gateway.ModeNone {
		if join == nil {
			return usage("--tailscale requires a Linux gateway built with -tags ts_omit_logtail,ts_omit_portmapper")
		}
		if !isPipe(input) {
			return usage("--tailscale requires the Tailscale auth key through a pipe on standard input")
		}
		key := readTailscaleAuthKey(input)
		if key == "" {
			return fail("pipe one Tailscale auth key to stdin and close the pipe within 10 seconds. Use printable ASCII without spaces, up to 4096 bytes including an optional final newline (LF only)")
		}
		cfg.Tailscale = true
		inbound.tailscale = &tailscaleAccess{join: join, key: key}
	}
	if o.auditEvents != "" {
		audit, err := openAuditEvents(o.auditEvents)
		if err != nil {
			return fail("%v", err)
		}
		defer audit.Close()
		cfg.EgressAudit = audit
	} else if cfg.Mode == gateway.ModeFull {
		// Share the failure with diagnostics so shutdown cannot block
		// trying to report a timeout on the same stderr pipe.
		stderr = withOutputDeadline(stderr)
		cfg.EgressAudit = stderr
	}
	// Ask for the signals before the ports open, so that none is missed.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(stop)
	var reload <-chan os.Signal
	if o.accessConfig != "" {
		// A reload can print to either stream. Keep shutdown bounded
		// even if the reader stops draining a pipe.
		stdout = withOutputDeadline(stdout)
		stderr = withOutputDeadline(stderr)
		reloadSignal := make(chan os.Signal, 1)
		signal.Notify(reloadSignal, syscall.SIGHUP)
		defer signal.Stop(reloadSignal)
		reload = reloadSignal
	}
	g, err := gateway.Start(cfg)
	if err != nil {
		return fail("%s", startProblem(err))
	}
	defer g.Close()
	panicStatus = stoppedMessage
	defer inbound.close()
	loadInbound := func() {
		if !g.PermitsInbound() {
			fmt.Fprintln(stderr, "prompt-jail-gateway: network mode none keeps inbound access closed. Restart with --network-mode allowlist or --network-mode full to enable inbound access.")
			return
		}
		problem := inbound.load(o.accessConfig, g, stdout, stderr)
		if problem == nil {
			return
		}
		if inbound.server == nil {
			reportInboundClosed(stderr, problem, inbound.retryHint())
		} else {
			fmt.Fprintf(stderr, "prompt-jail-gateway: cannot reload inbound access: %s. The previous access policy remains in effect.\n", terminal.Line(problem.Error()))
		}
	}

	switch cfg.Mode {
	case gateway.ModeNone:
		err = writeOutput("Network mode none blocks outbound connections, including TCP forwards and workstation services.\n")
	case gateway.ModeFull:
		err = writeOutput("Network mode full allows public destinations by host name, with %s explicitly granted.\n", count(allowList.Len()))
	default:
		err = writeOutput("Allowing %s.\n", count(allowList.Len()))
	}
	if err != nil {
		return fail("%v", err)
	}
	for _, endpoint := range g.Endpoints() {
		line := fmt.Sprintf("Listening for %s on %v", endpoint.Service, endpoint.Address)
		if endpoint.Target != "" {
			line += " -> " + endpoint.Target
		}
		if err := writeOutput("%s\n", line); err != nil {
			return fail("%v", err)
		}
	}
	if o.accessConfig != "" {
		loadInbound()
	}
	for {
		select {
		case <-stop:
			return commandline.ExitOK
		case <-reload:
			loadInbound()
		case announcement := <-inbound.announcement:
			if err := announceAccess(stdout, announcement.line); err != nil {
				inbound.stopServing()
				g.Close()
				return fail("cannot announce Tailscale access: %s\n%s %s", terminal.Line(err.Error()), stoppedMessage, restartTailscale)
			}
			close(announcement.published)
		case <-inbound.done():
			inbound.retireStopped(stderr, inbound.retryHint())
		case <-g.Failed():
			inbound.stopServing()
			return reportGatewayFailure(stderr, g.Err())
		}
	}
}

func reportGatewayFailure(stderr io.Writer, err error) int {
	if _, ok := errors.AsType[*gateway.EgressAuditError](err); ok {
		stderr = withOutputDeadline(stderr)
		fmt.Fprintf(stderr, "prompt-jail-gateway: %s\n%s\n", terminal.Line(err.Error()), stoppedMessage)
		return commandline.ExitFailure
	}
	return internalError(stderr, err.Error())
}

// internalError reports an error in the gateway's own code.
func internalError(stderr io.Writer, description string) int {
	fmt.Fprintf(stderr, "prompt-jail-gateway: %s\n%s %s with the lines above.\n", description, stoppedMessage, commandline.BugReport)
	return commandline.ExitFailure
}

// samePort returns the first two options that name the same port, and that
// port. A port of 0 is no port: the system chooses a different one for each.
func samePort(ports gateway.Ports) (first, second string, shared uint16) {
	all := []struct {
		option string
		port   uint16
	}{{"--dns-port", ports.DNS}, {"--tls-port", ports.TLS}, {"--http-port", ports.HTTP}}
	for i, a := range all {
		for _, b := range all[i+1:] {
			if a.port != 0 && a.port == b.port {
				return a.option, b.option, a.port
			}
		}
	}
	return "", "", 0
}

var dedicatedPortRemedies = map[gateway.Service]struct {
	permission string
	inUse      string
}{
	gateway.ServiceTCPForward: {
		permission: "Give the gateway permission to bind this port or choose another gateway port in --forward.",
		inUse:      "Free the port on the listen address or choose another gateway port in --forward.",
	},
	gateway.ServiceWorkstation: {
		permission: "The gateway listens on the service's own port. Give it permission to bind the port or run the workstation service on a different port.",
		inUse:      "The gateway listens on the service's own port. Free it on the listen address or run the workstation service on a different port.",
	},
}

// startProblem words the error of a gateway that could not start. For a port
// that could not be opened, it adds what a person can do about it.
func startProblem(err error) string {
	var listen *gateway.ListenError
	if !errors.As(err, &listen) {
		return err.Error()
	}
	remedy, dedicated := dedicatedPortRemedies[listen.Service]
	switch {
	case errors.Is(err, syscall.EACCES):
		if dedicated {
			return err.Error() + "\n" + remedy.permission
		}
		return err.Error() + "\nPorts below 1024 need special rights on most systems. To try the gateway out, choose other ports with --dns-port, --tls-port and --http-port."
	case errors.Is(err, syscall.EADDRINUSE):
		if dedicated {
			return err.Error() + "\n" + remedy.inUse
		}
		return err.Error() + "\nAnother program uses this port. Stop it, or choose another port with --dns-port, --tls-port or --http-port."
	case errors.Is(err, syscall.EADDRNOTAVAIL):
		return err.Error() + fmt.Sprintf("\nThis machine has no address %v. --listen takes an address that this machine or container has, such as 127.0.0.1.", listen.Address.Addr())
	}
	return err.Error()
}

// readAllowList reads the allow-list in the file at path. Without a path
// the list grants no host names.
func readAllowList(path string) (*gateway.AllowList, error) {
	if path == "" {
		return nil, nil
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read the allow-list %q: %w", path, withoutPath(err))
	}
	defer file.Close()
	list, err := gateway.ParseAllowList(file)
	var invalid *gateway.EntryError
	switch {
	case errors.As(err, &invalid):
		return nil, fmt.Errorf("the allow-list %q is not valid:\n%w", path, err)
	case err != nil:
		return nil, fmt.Errorf("cannot read the allow-list %q: %w", path, withoutPath(err))
	}
	return list, nil
}

// withoutPath returns the cause of a file error without the path, which the
// message names already, quoted.
func withoutPath(err error) error {
	var pathError *fs.PathError
	if errors.As(err, &pathError) {
		return pathError.Err
	}
	return err
}

// count returns "1 host name", "2 host names" and so on.
func count(hostNames int) string {
	if hostNames == 1 {
		return "1 host name"
	}
	return fmt.Sprintf("%d host names", hostNames)
}

// addresses is the value of the option --listen, which may be given more
// than once. String, Type and Set make it an option value that pflag can
// parse; the error of Set ends the "invalid value" message.
type addresses []netip.Addr

// String is what the help shows as the default: nothing, for no address.
func (a *addresses) String() string {
	if len(*a) == 0 {
		return ""
	}
	return fmt.Sprint([]netip.Addr(*a))
}

func (a *addresses) Type() string { return "address" }

// Set refuses what cannot be an address of the gateway, so that the mistake
// is reported as one of the command line.
func (a *addresses) Set(value string) error {
	parsed, _ := netip.ParseAddr(value)
	address, err := gateway.NormalizeListenAddress(parsed)
	if err != nil {
		return err
	}
	if slices.Contains(*a, address) {
		return errors.New("the option names this address twice")
	}
	*a = append(*a, address)
	return nil
}

// port is the value of an option that names a port.
type port uint16

func (p *port) String() string { return strconv.Itoa(int(*p)) }

func (p *port) Type() string { return "port" }

func (p *port) Set(value string) error {
	number, err := strconv.ParseUint(value, 10, 16)
	if err != nil {
		return errors.New("use a port number from 0 to 65535")
	}
	*p = port(number)
	return nil
}
