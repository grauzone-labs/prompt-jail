package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"reflect"
	"strings"
	"syscall"

	"github.com/grauzone-labs/prompt-jail/internal/gateway/access"
	"github.com/grauzone-labs/prompt-jail/internal/terminal"
)

type accessListener interface {
	ServePrivateListener(net.Listener)
	Address() netip.AddrPort
	Done() <-chan struct{}
	Err() error
	Close()
	Update(access.Config) error
}

// The route history outlives each individual listener.
type inboundAccess struct {
	server       accessListener
	history      access.RouteHistory
	tailscale    *tailscaleAccess
	announcement <-chan tailscaleAnnouncement
}

func (a *inboundAccess) done() <-chan struct{} {
	if a.server == nil {
		return nil
	}
	return a.server.Done()
}

func (a *inboundAccess) close() {
	a.stopServing()
	a.tailscale.waitForCleanup()
}

// On listener loss the event loop must remain available for reloads,
// termination and audit failures. Only process shutdown waits for cleanup.
func (a *inboundAccess) stopServing() {
	if a.server == nil {
		return
	}
	a.tailscale.stop()
	a.announcement = nil
	a.server.Close()
	a.server = nil
}

const retryInbound = "Egress is running. Resolve the error and send SIGHUP to retry inbound access."
const retryingInbound = "Retrying inbound access on this SIGHUP."

// A reload already in progress reports Tailscale recovery with its outcome.
func (a *inboundAccess) retryHint() string {
	return retryInbound + a.tailscale.recovery()
}

func reportInboundClosed(stderr io.Writer, cause error, recovery string) {
	fmt.Fprintf(stderr, "prompt-jail-gateway: inbound access is closed: %s. %s\n", terminal.Line(fmt.Sprint(cause)), recovery)
}

// A reload and a listener failure can be ready together. Keep the
// original failure diagnostic even when this reload reopens the listener.
func (a *inboundAccess) retireStopped(stderr io.Writer, recovery string) {
	select {
	case <-a.done():
		cause := a.server.Err()
		a.stopServing()
		reportInboundClosed(stderr, cause, recovery)
	default:
	}
}

// load silently updates a running listener or announces a newly opened one.
// If the listener stops during reload, report the cause and retry once.
func (a *inboundAccess) load(path string, egress access.Reservations, stdout, stderr io.Writer) error {
	config, err := readAccessFile(path)
	a.retireStopped(stderr, retryingInbound)
	if err != nil {
		return err
	}
	if a.server != nil {
		err := a.server.Update(config)
		// The listener may have stopped while Update checked the policy.
		a.retireStopped(stderr, retryingInbound)
		if a.server != nil {
			return err
		}
	}
	server, err := access.Start(config, egress, &a.history)
	if err != nil {
		return err
	}
	a.server = server
	if err := announceAccess(stdout, fmt.Sprintf("Listening for access on %v", server.Address())); err != nil {
		fmt.Fprintf(stderr, "prompt-jail-gateway: cannot announce inbound access: %s\n", terminal.Line(err.Error()))
	}
	a.announcement = a.tailscale.start(server, stderr)
	if a.tailscale != nil && a.announcement == nil {
		fmt.Fprintln(stderr, "prompt-jail-gateway: workstation listener reopened."+a.tailscale.recovery())
	}
	return nil
}

func announceAccess(stdout io.Writer, line string) error {
	n, err := fmt.Fprintln(stdout, line)
	if err == nil && n != len(line)+1 {
		return io.ErrShortWrite
	}
	return err
}

// readAccessFile reads the private JSON file without echoing its values.
func readAccessFile(path string) (access.Config, error) {
	var config access.Config
	// Check before opening so an accidental FIFO cannot block the gateway.
	info, err := os.Stat(path)
	if err != nil {
		return config, fmt.Errorf("cannot inspect access configuration %q: %w", path, withoutPath(err))
	}
	if err := checkAccessFileMode(path, info.Mode()); err != nil {
		return config, err
	}
	// Non-blocking open also covers a FIFO replacing the checked path.
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return config, fmt.Errorf("cannot open access configuration %q: %w", path, withoutPath(err))
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return config, fmt.Errorf("cannot inspect access configuration %q: %w", path, withoutPath(err))
	}
	if err := checkAccessFileMode(path, info.Mode()); err != nil {
		return config, err
	}
	const maxAccessFile = 64 << 10
	data, err := io.ReadAll(io.LimitReader(file, maxAccessFile+1))
	if err != nil {
		return config, fmt.Errorf("cannot read access configuration %q: %w", path, withoutPath(err))
	}
	if len(data) > maxAccessFile {
		return config, errors.New("the access configuration is larger than 64 KiB")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	// Decode the addresses as strings so their errors can name the field
	// without echoing a private configuration value.
	document := struct {
		*access.Config
		Listen         string `json:"listen"`
		AgentContainer string `json:"agent_container"`
	}{Config: &config}
	if err := decoder.Decode(&document); err != nil {
		var syntax *json.SyntaxError
		var wrongType *json.UnmarshalTypeError
		switch {
		case errors.Is(err, io.EOF):
			return config, errors.New("the access configuration is empty")
		case errors.Is(err, io.ErrUnexpectedEOF):
			return config, errors.New("the access configuration ends before the JSON object is complete")
		case errors.As(err, &syntax):
			return config, fmt.Errorf("invalid JSON at byte %d in the access configuration", syntax.Offset)
		case errors.As(err, &wrongType):
			return config, accessValueProblem(wrongType)
		case strings.HasPrefix(err.Error(), "json: unknown field "):
			return config, errors.New("the access configuration has an unknown field. See Inbound access in README.md for the supported fields")
		default:
			return config, errors.New("invalid access configuration JSON")
		}
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return config, errors.New("the access configuration must contain one JSON object")
	}
	config.Listen, err = netip.ParseAddrPort(document.Listen)
	if err != nil {
		return config, errors.New("listen needs an IP address and port, such as 127.0.0.1:7000")
	}
	config.AgentContainer, err = netip.ParseAddr(document.AgentContainer)
	if err != nil {
		return config, errors.New("agent_container needs an IP address, such as 127.0.0.3")
	}
	return config, nil
}

// accessValueProblem names only known top-level fields. A decoder error
// can otherwise include a private value or a user-supplied route key.
func accessValueProblem(err *json.UnmarshalTypeError) error {
	field, _, _ := strings.Cut(err.Field, ".")
	var expected string
	switch field {
	case "listen", "agent_container", "token":
		expected = "a JSON string"
	case "user_facing_ssh":
		expected = "true or false"
	case "user_facing_ssh_port":
		expected = "a whole number from 0 to 65535"
	case "routes":
		expected = "a JSON object that maps tool host names to port numbers"
		if err.Type.Kind() == reflect.Uint16 {
			expected = "port numbers from 1 to 65535"
		}
	default:
		return fmt.Errorf("invalid JSON value at byte %d in the access configuration", err.Offset)
	}
	return fmt.Errorf("invalid JSON value at byte %d in the access configuration. The %s field needs %s", err.Offset, field, expected)
}

// checkAccessFileMode checks that the access configuration is an owner-only
// regular file.
func checkAccessFileMode(path string, mode os.FileMode) error {
	if !mode.IsRegular() || mode.Perm()&0o077 != 0 {
		return fmt.Errorf("access configuration %q must be a regular file accessible only to its owner (use mode 0600)", path)
	}
	return nil
}
