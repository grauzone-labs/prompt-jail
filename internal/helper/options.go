//go:build linux && !android && (amd64 || arm64)

package helper

import (
	"errors"
	"fmt"
	"io"
	"net/netip"
	"time"
	"unicode/utf8"

	"github.com/spf13/pflag"
)

// options is what the command line of the helper asks for.
type options struct {
	// servicesFile is the path of the services file, or empty.
	servicesFile string
	// managementListen is the address of the management endpoint, or empty
	// for a helper without one.
	managementListen string
	// managementKeyFile is the path of the file with the management key.
	managementKeyFile string
	// stopTimeout limits the wait after SIGTERM and, separately, the
	// wait for the previous process group on restart.
	stopTimeout time.Duration
	help        bool
	version     bool
}

// defaultStopTimeout leaves a margin to the ten seconds after which Podman
// kills a container that it asked to stop.
const defaultStopTimeout = 5 * time.Second

const helpText = `prompt-jail-helper is the first process in the agent container of a sandbox.
prompt-jail will start it inside the sandbox. See "Try it by hand" in
docs/helper.md to run it today.

The agent container is the part of a sandbox in which agents and their tools
run. The helper does three things in it:

  - It starts the services that the definitions of the installed components
    declare, such as a tool's web interface or a database server, each as
    the user its declaration names. It stops them on request and reports
    their state.
  - It does what the first process of a Linux system must do. It cleans up
    every process that has ended and that no other process cleans up, and it
    acts on the signals it receives: it stops everything or passes the
    signal on (see Signals).
  - It serves the management endpoint, if asked to: an SSH server through
    which prompt-jail will manage a sandbox that runs on another machine.
    The endpoint accepts one key only, the sandbox's management key.

In a sandbox, the helper runs as root. It checks the owner and write
permissions of the services file and the management key file.

Usage:
  prompt-jail-helper [options]

Examples:
  # Supervise the services declared in a file
  prompt-jail-helper --services /etc/prompt-jail/services.json

  # Serve the management endpoint as well
  prompt-jail-helper --services /etc/prompt-jail/services.json \
      --management-listen 10.89.0.2:2222 \
      --management-key /etc/prompt-jail/management-key.pub

  # Allow 8 seconds before SIGKILL and up to 8 seconds for the restart wait
  prompt-jail-helper --services /etc/prompt-jail/services.json \
      --stop-timeout 8s

Options:
%s
Use --management-listen and --management-key together to enable the endpoint.
Pass an IP address and port, such as 10.89.0.2:2222, to --management-listen.
The addresses 0.0.0.0 and [::] are wildcards. Use a specific IP address to
limit where the endpoint listens. Pass the file holding the public half of
the management key to --management-key. Its key line starts with "ssh-ed25519".

A time is a number with a unit, such as 500ms, 5s or 1m30s. The stop timeout
limits how long the helper waits after SIGTERM before sending SIGKILL.
If a service is stopping, a start request waits for its process to end.
This wait has no fixed deadline.

After a stop or exit, the restart wait gives the previous process group
up to the same --stop-timeout to empty. If processes remain, the start
fails. A stop during the restart wait cancels the pending start.
You can try again later.

During shutdown the stop timeouts of different services overlap. Allow time
after the stop timeout to clean up services, plus up to 3 seconds to drain
output. Podman waits 10 seconds by default before killing the container.

Signals:
  SIGTERM, SIGINT, SIGPWR   The helper sends SIGTERM to each service to ask
                            it to end. If a service still runs after the stop
                            timeout, the helper sends SIGKILL to its process
                            group. Once all services end, the helper exits.
  SIGHUP, SIGQUIT,          The helper passes the signal on to every running
  SIGUSR1, SIGUSR2          service.

Exit codes:
  0  the helper stopped its services and ended, or showed help or version
  1  the helper failed to start or ended because of an internal error,
     or it could not write the help or version
  2  the command line was not understood, and nothing ran

docs/helper.md in the repository of prompt-jail describes the services file,
the management key and the requests of the management endpoint.
`

// parseOptions reads the command line of the helper. It returns a
// usageError for a command line it does not understand.
func parseOptions(args []string) (options, string, error) {
	parsed := options{stopTimeout: defaultStopTimeout}
	flags := pflag.NewFlagSet("prompt-jail-helper", pflag.ContinueOnError)
	flags.SetOutput(io.Discard) // Main prints errors and help itself
	flags.SortFlags = false
	flags.StringVar(&parsed.servicesFile, "services", "", "Read the services to supervise from `file`")
	flags.StringVar(&parsed.managementListen, "management-listen", "", "Serve the management endpoint on `address`")
	flags.StringVar(&parsed.managementKeyFile, "management-key", "", "Read the public half of the management key from `file`")
	flags.Var(&stopTimeoutValue{&parsed.stopTimeout}, "stop-timeout", "Set the `time` before SIGKILL and the maximum restart wait")
	flags.BoolVarP(&parsed.help, "help", "h", false, "Show this help")
	flags.BoolVar(&parsed.version, "version", false, "Show the version of prompt-jail-helper")
	help := fmt.Sprintf(helpText, flags.FlagUsages())

	if err := flags.Parse(args); err != nil {
		return parsed, help, optionError(err)
	}
	switch {
	case parsed.help || parsed.version:
		return parsed, help, nil
	case flags.NArg() > 0:
		return parsed, help, usageErrorf("unexpected argument %q", flags.Arg(0))
	case parsed.managementListen != "" && parsed.managementKeyFile == "":
		return parsed, help, usageErrorf("option --management-listen needs --management-key: the endpoint accepts that key only")
	case parsed.managementListen == "" && parsed.managementKeyFile != "":
		return parsed, help, usageErrorf("option --management-key needs --management-listen: without an address there is no management endpoint")
	}
	if parsed.managementListen != "" {
		// A name or a missing address would leave open where the endpoint
		// listens. Every address of the agent container is a choice that
		// has to be written out, as 0.0.0.0 or [::].
		if _, err := netip.ParseAddrPort(parsed.managementListen); err != nil {
			return parsed, help, usageErrorf("invalid value %q for option --management-listen: use an IP address and a port up to 65535, such as \"10.89.0.2:2222\"", parsed.managementListen)
		}
	}
	return parsed, help, nil
}

// stopTimeoutValue is the value of the option --stop-timeout.
type stopTimeoutValue struct{ timeout *time.Duration }

func (v *stopTimeoutValue) String() string {
	if v.timeout == nil {
		return ""
	}
	return v.timeout.String()
}

func (v *stopTimeoutValue) Type() string { return "time" }

func (v *stopTimeoutValue) Set(text string) error {
	timeout, err := time.ParseDuration(text)
	if err != nil || timeout <= 0 {
		return errors.New(`use a time greater than zero with a unit, such as "500ms", "5s" or "1m30s"`)
	}
	*v.timeout = timeout
	return nil
}

// usageError is a command line that the helper did not understand.
type usageError struct{ message string }

func (e *usageError) Error() string { return e.message }

func usageErrorf(format string, args ...any) error {
	return &usageError{fmt.Sprintf(format, args...)}
}

// optionError words an option the command line got wrong the way
// prompt-jail does. pflag, the library that reads the options, speaks of
// "flags" and "shorthands"; prompt-jail calls them options.
func optionError(err error) error {
	var (
		unknown       *pflag.NotExistError
		valueRequired *pflag.ValueRequiredError
		invalidValue  *pflag.InvalidValueError
		invalidSyntax *pflag.InvalidSyntaxError
	)
	switch {
	case errors.As(err, &unknown):
		option := "--" + unknown.GetSpecifiedName()
		if letters := unknown.GetSpecifiedShortnames(); letters != "" {
			// A one-letter option such as -x. pflag reports the letters as
			// typed from the unknown one on.
			_, size := utf8.DecodeRuneInString(letters)
			option = "-" + letters[:size]
		}
		return usageErrorf("unknown option %q", option)
	case errors.As(err, &valueRequired):
		return usageErrorf("option --%s needs a value", valueRequired.GetFlag().Name)
	case errors.As(err, &invalidValue):
		return usageErrorf("invalid value %q for option --%s: %v",
			invalidValue.GetValue(), invalidValue.GetFlag().Name, errors.Unwrap(invalidValue))
	case errors.As(err, &invalidSyntax):
		return usageErrorf("invalid option %q", invalidSyntax.GetSpecifiedFlag())
	}
	return usageErrorf("%v", err)
}
