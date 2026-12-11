package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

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
	o.port = 9418
	flags.StringVar(&o.providers, "broker-providers", "", "Read connected Git providers from a JSON `file`")
	flags.StringVar(&o.socket, "broker-socket", "", "Listen for credential management at a private Unix socket `path`")
	flags.StringVar(&o.audit, "broker-audit", "", "Append credential broker events to a private JSON lines `file`")
	flags.Var((*port)(&o.port), "git-port", "Accept requests for the credential broker on `port`")
}

func (o brokerOptions) configured() bool { return o.providers != "" }

func (o brokerOptions) validate(flags *pflag.FlagSet) error {
	if !flags.Changed("broker-providers") && !flags.Changed("broker-socket") &&
		!flags.Changed("broker-audit") && !flags.Changed("git-port") {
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
		return nil, errors.New("cannot read the credential broker provider file")
	}
	defer file.Close()
	reader := &io.LimitedReader{R: file, N: 1<<20 + 1}
	d := json.NewDecoder(reader)
	d.DisallowUnknownFields()
	var providers []credentialbroker.Provider
	if err := d.Decode(&providers); err != nil || d.Decode(new(json.RawMessage)) != io.EOF || reader.N == 0 {
		return nil, errors.New("the credential broker provider file must contain one JSON array of provider definitions")
	}
	return credentialbroker.NewProviders(providers)
}

func openBrokerAudit(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, errors.New("cannot open the credential broker audit file")
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		file.Close()
		return nil, errors.New("the credential broker audit file must be a private regular file (mode 0600)")
	}
	return file, nil
}

const brokerUsage = `Usage:
  prompt-jail-gateway broker status <socket>
  prompt-jail-gateway broker put <socket> <provider-id>
  prompt-jail-gateway broker delete <socket> <provider-id>

Use put for handover or rotation. It reads the token from standard input.
`

func runBrokerCommand(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprint(stdout, brokerUsage)
		return commandline.ExitOK
	}
	method, path := "", "/providers"
	switch {
	case len(args) == 2 && args[0] == "status":
		method = http.MethodGet
	case len(args) == 3 && args[0] == "put":
		method = http.MethodPut
	case len(args) == 3 && args[0] == "delete":
		method = http.MethodDelete
	default:
		fmt.Fprint(stderr, brokerUsage)
		return commandline.ExitUsage
	}

	fail := func(message string) int {
		fmt.Fprintln(stderr, "prompt-jail-gateway: "+message)
		return commandline.ExitFailure
	}
	socket := args[1]
	var body io.Reader
	if method != http.MethodGet {
		id := args[2]
		if id == "" || strings.ContainsAny(id, "/\\%?#") {
			return fail("give the ID of a connected Git provider")
		}
		path += "/" + url.PathEscape(id)
	}
	if method == http.MethodPut {
		if file, ok := stdin.(*os.File); ok {
			info, err := file.Stat()
			if err != nil || info.Mode()&os.ModeCharDevice != 0 {
				return fail("pipe the token on standard input through the management channel")
			}
		}
		token, err := io.ReadAll(io.LimitReader(stdin, credentialbroker.MaxTokenBytes+1))
		defer clear(token)
		if err != nil || len(token) > credentialbroker.MaxTokenBytes {
			return fail("cannot read a token within the size limit from standard input")
		}
		// Accept one final line ending when the management channel writes a line.
		token = bytes.TrimSuffix(bytes.TrimSuffix(token, []byte("\n")), []byte("\r"))
		body = bytes.NewReader(token)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "http://gateway"+path, body)
	if err != nil {
		return fail("cannot create the credential broker management request")
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return credentialbroker.DialManagement(ctx, socket)
		},
		DisableKeepAlives: true,
	}
	res, err := transport.RoundTrip(req)
	if err != nil {
		return fail("cannot reach the gateway's credential broker management socket")
	}
	defer res.Body.Close()
	switch {
	case method == http.MethodGet && res.StatusCode == http.StatusOK:
		var status []credentialbroker.ProviderStatus
		if err := json.NewDecoder(res.Body).Decode(&status); err != nil {
			return fail("cannot read credential broker status")
		}
		if err := json.NewEncoder(stdout).Encode(status); err != nil {
			return fail("cannot write credential broker status")
		}
	case method != http.MethodGet && res.StatusCode == http.StatusNoContent:
	case res.StatusCode == http.StatusNotFound:
		return fail("the credential broker does not recognise this provider ID")
	case res.StatusCode == http.StatusBadRequest:
		return fail("the token must be nonempty visible ASCII within the size limit")
	default:
		return fail("the credential broker rejected the management request")
	}
	return commandline.ExitOK
}
