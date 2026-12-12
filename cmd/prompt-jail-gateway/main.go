// Command prompt-jail-gateway is the gateway of a sandbox: the program that
// runs in the gateway container, beside the agent container, as the agent
// container's only network peer.
//
// The gateway runs for the lifetime of the sandbox. Its broker commands
// manage tokens and audit files through the running gateway's private socket.
package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"syscall"

	"github.com/spf13/pflag"
	_ "golang.org/x/crypto/x509roots/fallback" // Provider trust in the binary-only image.

	"github.com/grauzone-labs/prompt-jail/internal/commandline"
	"github.com/grauzone-labs/prompt-jail/internal/gateway"
	"github.com/grauzone-labs/prompt-jail/internal/gateway/credentialbroker"
	"github.com/grauzone-labs/prompt-jail/internal/terminal"
	"github.com/grauzone-labs/prompt-jail/internal/version"
)

const stoppedMessage = "The gateway has stopped and forwards nothing."

// help is the help of the program, in the order of the help of prompt-jail.
// The one %s stands for the list of options.
const help = `prompt-jail-gateway is the gateway of a sandbox: the one thing the agent
container can reach on the network. It checks host names for forwarding and
checks both host and organisation for Git through the credential broker.

This is an early version. No command of prompt-jail starts the gateway yet,
so today you start it by hand, to try it out. Later versions of prompt-jail
start it in a container beside the agent container.

What the gateway does:

  - It answers the DNS queries of the agent container, with which programs
    ask for the address of a host name. For a host name on the allow-list it
    answers with its own address, so that the connection comes to the
    gateway. For every other name it answers that the name does not exist.
    It answers DNS queries from the allow-list alone.
  - It forwards a TLS connection (HTTPS, for example) to port 443 of the host
    that the connection names when it begins, and a plain HTTP connection to
    port 80 of the host in its Host header, if the allow-list holds that
    host. It refuses every other connection.
  - It passes TLS through unchanged.
  - The optional credential broker accepts requests at the Git endpoint and
    opens HTTPS to the connected Git provider.

The allow-list is a text file with one host name per line, such as
api.example.com. A name allows that host alone, not the hosts below it:
example.com does not allow www.example.com. Upper and lower case make no
difference. Empty lines and lines that start with # are skipped. The gateway
reads the file once, when it starts.

When it starts, the gateway prints how many host names it allows and where
it listens. The credential broker records Git events in its audit file and
warns when it approaches or reaches an audit allowance. Capacity warnings
contain no request data. The gateway runs until it is stopped with Ctrl+C or
receives SIGTERM, the signal used to stop a container.

Exit codes:
  0  the command succeeded or the gateway stopped normally
  1  the gateway or a credential management command failed
  2  the command line was not understood, and nothing ran

Usage:
  prompt-jail-gateway --listen <address> [options]
  prompt-jail-gateway broker status <socket>
  prompt-jail-gateway broker rotate-audit <socket>
  prompt-jail-gateway broker <put|delete> <socket> <provider-id>

Examples:
  # Try it on your workstation with host names from bin/allow-list.txt.
  # These ports need no special rights.
  prompt-jail-gateway --listen 127.0.0.1 --allow-list bin/allow-list.txt \
      --dns-port 1053 --tls-port 8443 --http-port 8080

  # Start with an empty allow-list. The gateway refuses every name.
  # Let the system choose the ports.
  prompt-jail-gateway --listen 127.0.0.1 --dns-port 0 --tls-port 0 --http-port 0

  # In a gateway container: allow the host names in a file
  prompt-jail-gateway --listen 10.89.0.2 --allow-list /etc/allow-list

  # Enable the Git endpoint on the sandbox's internal network.
  prompt-jail-gateway --listen 10.89.0.2 \
      --broker-providers /etc/prompt-jail/git-providers.json \
      --broker-socket /run/prompt-jail/credentials.sock \
      --broker-audit /var/log/prompt-jail/git.jsonl

Options:
%s
--listen takes an address that the machine or container of the gateway has:
127.0.0.1 on your workstation, and in a sandbox the address of the gateway
container on the network it shares with the agent container (10.89.0.2 in
the container example). Give the option once for every such address.
The gateway listens on the given addresses and returns them in DNS answers
for allowed names.

The default ports are 53 for DNS, 443 for TLS, 80 for plain HTTP and 8081 for
the optional Git endpoint. With a port of 0 the system chooses a free one for
each address.

On Linux, enable the credential broker with --broker-providers, --broker-socket
and --broker-audit together. Run "prompt-jail-gateway broker --help" for
management usage. For the provider file format and examples, see
https://github.com/grauzone-labs/prompt-jail/blob/main/docs/credential-broker.md
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// options are what the command line says.
type options struct {
	listen    addresses
	allowList string
	ports     gateway.Ports
	broker    brokerOptions
}

// run executes the command line in args, without the program name, and
// returns the process exit code.
func run(args []string, stdout, stderr io.Writer) (code int) {
	return runWithInput(args, os.Stdin, stdout, stderr)
}

func runWithInput(args []string, stdin io.Reader, stdout, stderr io.Writer) (code int) {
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

	if len(args) > 0 && args[0] == "broker" {
		code, err := runBrokerCommand(args[1:], stdin, stdout, stderr)
		if err != nil {
			return fail("%v", err)
		}
		return code
	}

	o := options{ports: gateway.StandardPorts()}
	flags := pflag.NewFlagSet("prompt-jail-gateway", pflag.ContinueOnError)
	// Errors and help are printed here, in one place, not by pflag.
	flags.SetOutput(io.Discard)
	flags.Usage = func() {}
	flags.SortFlags = false
	// A name in backquotes is the word the help shows for the option's value.
	flags.Var(&o.listen, "listen", "Listen on `address`, one this machine has (required)")
	flags.StringVar(&o.allowList, "allow-list", "", "Allow the host names in `file`; without it, nothing")
	flags.Var((*port)(&o.ports.DNS), "dns-port", "Answer DNS queries on `port`")
	flags.Var((*port)(&o.ports.TLS), "tls-port", "Accept TLS connections on `port`")
	flags.Var((*port)(&o.ports.HTTP), "http-port", "Accept plain HTTP connections on `port`")
	o.broker.flags(flags)
	showVersion := flags.Bool("version", false, "Show the version of prompt-jail-gateway")
	showHelp := flags.BoolP("help", "h", false, "Show this help")

	if err := flags.Parse(args); err != nil {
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
	case flags.NArg() > 0:
		return usage("unexpected argument %q: prompt-jail-gateway takes options only", flags.Arg(0))
	case len(o.listen) == 0:
		return usage("option --listen is missing: give the address on which the gateway listens, such as 127.0.0.1 on your workstation")
	case flags.Changed("allow-list") && o.allowList == "":
		return usage("option --allow-list has an empty value: give the path of the file, or leave the option out to allow nothing")
	}
	if err := o.broker.validate(flags); err != nil {
		return usage("%v", err)
	}
	var gitPort uint16
	if o.broker.configured() {
		gitPort = o.broker.port
	}
	if first, second, shared := samePort(o.ports, gitPort); shared != 0 {
		return usage("options %s and %s name the same port %d: each service needs a port of its own", first, second, shared)
	}

	allowList, err := readAllowList(o.allowList)
	if err != nil {
		return fail("%v", err)
	}
	// Ask for the signals before the ports open, so that none is missed.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(stop)
	cfg := gateway.Config{AllowList: allowList, Addresses: o.listen, Ports: o.ports}
	var providers *credentialbroker.Providers
	if o.broker.configured() {
		providers, err = readProviders(o.broker.providers)
		if err != nil {
			return fail("%v", err)
		}
		cfg.GitHosts = providers.Hosts()
	}
	g, err := gateway.Start(cfg)
	if err != nil {
		return fail("%s", startProblem(err))
	}
	defer g.Close()
	panicStatus = stoppedMessage

	var broker *credentialbroker.Broker
	var brokerFailed <-chan struct{}
	if providers != nil {
		audit, err := credentialbroker.OpenAudit(o.broker.audit, stderr)
		if err != nil {
			return fail("%v", err)
		}
		defer func() {
			if err := audit.Close(); err != nil && code == commandline.ExitOK {
				code = fail("cannot finish writing the credential broker audit file")
			}
		}()
		broker, err = credentialbroker.Start(credentialbroker.Config{
			Providers: providers, Addresses: o.listen, Port: o.broker.port,
			Socket: o.broker.socket, Audit: audit, Reach: g.ReachGitHost,
		})
		if err != nil {
			return fail("%v", err)
		}
		defer broker.Close()
		brokerFailed = broker.Failed()
	}
	if err := writeOutput("Allowing %s.\n", count(allowList.Len())); err != nil {
		return fail("%v", err)
	}
	for _, endpoint := range g.Endpoints() {
		if err := writeOutput("Listening for %s on %v\n", endpoint.Service, endpoint.Address); err != nil {
			return fail("%v", err)
		}
	}
	if broker != nil {
		for _, address := range broker.Endpoints() {
			if err := writeOutput("Listening for Git on %v\n", address); err != nil {
				return fail("%v", err)
			}
		}
	}
	select {
	case <-stop:
		return commandline.ExitOK
	case <-g.Failed():
		return internalError(stderr, g.Err().Error())
	case <-brokerFailed:
		return internalError(stderr, broker.Err().Error())
	}
}

// internalError reports an error in the gateway's own code.
func internalError(stderr io.Writer, description string) int {
	fmt.Fprintf(stderr, "prompt-jail-gateway: %s\n%s %s with the lines above.\n", description, stoppedMessage, commandline.BugReport)
	return commandline.ExitFailure
}

// samePort returns the first two options that name the same port, and that
// port. A port of 0 is no port: the system chooses a different one for each.
func samePort(ports gateway.Ports, gitPort uint16) (first, second string, shared uint16) {
	all := []struct {
		option string
		port   uint16
	}{{"--dns-port", ports.DNS}, {"--tls-port", ports.TLS}, {"--http-port", ports.HTTP}, {"--broker-port", gitPort}}
	for i, a := range all {
		for _, b := range all[i+1:] {
			if a.port != 0 && a.port == b.port {
				return a.option, b.option, a.port
			}
		}
	}
	return "", "", 0
}

// startProblem words the error of a gateway that could not start. For a port
// that could not be opened, it adds what a person can do about it.
func startProblem(err error) string {
	var listen *gateway.ListenError
	if !errors.As(err, &listen) {
		return err.Error()
	}
	switch {
	case errors.Is(err, syscall.EACCES):
		return err.Error() + "\nPorts below 1024 need special rights on most systems. To try the gateway out, choose other ports with --dns-port, --tls-port and --http-port."
	case errors.Is(err, syscall.EADDRINUSE):
		return err.Error() + "\nAnother program uses this port. Stop it, or choose another port with --dns-port, --tls-port or --http-port."
	case errors.Is(err, syscall.EADDRNOTAVAIL):
		return err.Error() + fmt.Sprintf("\nThis machine has no address %v. --listen takes an address that this machine or container has, such as 127.0.0.1.", listen.Address.Addr())
	}
	return err.Error()
}

// readAllowList reads the allow-list in the file at path. Without a path
// there is no list, and the gateway allows nothing.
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
