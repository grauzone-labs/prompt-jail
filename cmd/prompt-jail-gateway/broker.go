package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/spf13/pflag"

	"github.com/grauzone-labs/prompt-jail/internal/commandline"
	"github.com/grauzone-labs/prompt-jail/internal/gateway/credentialbroker"
)

type brokerOptions struct {
	providers string
	socket    string
	audit     string
	port      uint16
}

func (o *brokerOptions) flags(flags *pflag.FlagSet) {
	o.port = 8081
	flags.StringVar(&o.providers, "broker-providers", "", "Read connected Git providers from a JSON `file`")
	flags.StringVar(&o.socket, "broker-socket", "", "Listen for credential management at a private Unix socket `path`")
	flags.StringVar(&o.audit, "broker-audit", "", "Append credential broker events to a private JSON lines `file`")
	flags.Var((*port)(&o.port), "broker-port", "Listen on `port` for the Git endpoint")
}

func (o brokerOptions) configured() bool { return o.providers != "" }

func (o brokerOptions) validate(flags *pflag.FlagSet) error {
	if !flags.Changed("broker-providers") && !flags.Changed("broker-socket") &&
		!flags.Changed("broker-audit") && !flags.Changed("broker-port") {
		return nil
	}
	if o.providers == "" || o.socket == "" || o.audit == "" {
		return errors.New("give --broker-providers, --broker-socket and --broker-audit together to enable the credential broker")
	}
	return nil
}

func readProviders(path string) (*credentialbroker.Providers, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cannot read the credential broker provider file. Check that it exists and the gateway user can read it")
	}
	defer file.Close()
	reader := &io.LimitedReader{R: file, N: 1<<20 + 1}
	d := json.NewDecoder(reader)
	d.DisallowUnknownFields()
	var providers []credentialbroker.Provider
	if err := d.Decode(&providers); err != nil || d.Decode(new(json.RawMessage)) != io.EOF || reader.N == 0 {
		if reader.N == 0 {
			return nil, errors.New("the credential broker provider file exceeds 1 MiB")
		}
		return nil, errors.New("the credential broker provider file must be a JSON array with only these string fields: id, kind, host and organisation")
	}
	return credentialbroker.NewProviders(providers)
}

const brokerUsage = `Usage:
  prompt-jail-gateway broker status <socket>
  prompt-jail-gateway broker put <socket> <provider-id>
  prompt-jail-gateway broker delete <socket> <provider-id>
  prompt-jail-gateway broker rotate-audit <socket>

Run these commands as the gateway user on Linux. Use an absolute socket path.
put hands over or replaces a token from standard input, with 1 to 4096
visible ASCII characters. It refuses terminals and other character devices.
delete withdraws the token for a connected Git provider.
status prints provider and audit status as JSON and warnings on standard error.
rotate-audit keeps the current file as the .previous archive, starts a new audit
file and prints the archive path.

Exit codes:
  0  success
  1  the management command failed
  2  the command line was not understood
`

func runBrokerCommand(args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if len(args) > 0 && (args[len(args)-1] == "--help" || args[len(args)-1] == "-h") {
		_, err := fmt.Fprint(stdout, brokerUsage)
		return commandline.ExitOK, err
	}
	if len(args) < 2 {
		return brokerUsageError(stderr)
	}
	client := credentialbroker.NewManagementClient(args[1])
	switch {
	case len(args) == 2 && args[0] == "status":
		status, err := client.Status(context.Background())
		if err != nil {
			return commandline.ExitFailure, err
		}
		if err := json.NewEncoder(stdout).Encode(status); err != nil {
			return commandline.ExitFailure, errors.New("cannot write credential broker status")
		}
		status.Audit.WriteWarnings(stderr)
	case len(args) == 2 && args[0] == "rotate-audit":
		rotation, err := client.RotateAudit(context.Background())
		if err != nil {
			return commandline.ExitFailure, err
		}
		if !rotation.Durable {
			credentialbroker.AuditStatus{DirectorySyncPending: true}.WriteWarnings(stderr)
		}
		if _, err := fmt.Fprintln(stdout, rotation.Archive); err != nil {
			return commandline.ExitFailure, errors.New("cannot write the credential broker audit archive path")
		}
	case len(args) == 3 && args[0] == "put":
		if err := putBrokerToken(client, args[2], stdin); err != nil {
			return commandline.ExitFailure, err
		}
	case len(args) == 3 && args[0] == "delete":
		if err := client.Delete(context.Background(), args[2]); err != nil {
			return commandline.ExitFailure, err
		}
	default:
		return brokerUsageError(stderr)
	}
	return commandline.ExitOK, nil
}

func brokerUsageError(stderr io.Writer) (int, error) {
	_, err := fmt.Fprintln(stderr, "prompt-jail-gateway: give a broker command and its required arguments")
	if err != nil {
		return commandline.ExitFailure, err
	}
	_, err = fmt.Fprint(stderr, brokerUsage)
	return commandline.ExitUsage, err
}

func putBrokerToken(client *credentialbroker.ManagementClient, id string, stdin io.Reader) error {
	if file, ok := stdin.(*os.File); ok {
		info, err := file.Stat()
		if err != nil || info.Mode()&os.ModeCharDevice != 0 {
			return errors.New("standard input must not be a terminal or device. Pipe the token through the management channel")
		}
	}
	// The channel may append one line ending. Count it separately from the token.
	var input [credentialbroker.MaxTokenBytes + 3]byte
	defer clear(input[:])
	token, err := credentialbroker.ReadTokenInput(stdin, input[:])
	if err != nil {
		return errors.New("cannot read a token within the size limit from standard input")
	}
	token = bytes.TrimSuffix(bytes.TrimSuffix(token, []byte("\n")), []byte("\r"))
	return client.Put(context.Background(), id, token)
}
