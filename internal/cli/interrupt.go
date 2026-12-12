package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/grauzone-labs/prompt-jail/internal/commandline"
	"github.com/grauzone-labs/prompt-jail/internal/terminal"
)

// A command that can make changes keeps its account until publication.
// Only the command goroutine calls interruptFailure, after execution ends.
type interruptReporter interface {
	interruptFailure(cause error) error
}

type interruptState struct {
	jsonOutput   atomic.Bool
	forcedAdvice atomic.Pointer[string]
	reporter     interruptReporter
}

type interruptStateKey struct{}

// Commands executed directly outside run have no signal listener.
func interruptStateFrom(ctx context.Context) *interruptState {
	state, _ := ctx.Value(interruptStateKey{}).(*interruptState)
	return state
}

// recordOutput publishes the selected mode to the signal listener.
func (state *interruptState) recordOutput(format outputFormat) {
	state.jsonOutput.Store(format == formatJSON)
}

// recordParsedOutput replaces the raw guess only after cobra has parsed
// the options. Call before the action for a forced exit, and after ExecuteC
// for argument errors that bypass the pre-run hook. Both use the same flag.
func (state *interruptState) recordParsedOutput(cmd *cobra.Command, err error) {
	var parseErr *optionParseError
	if cmd.DisableFlagParsing || errors.As(err, &parseErr) {
		return
	}
	root := cmd.Root()
	format := outputFormat(root.Flag(outputOption).Value.String())
	state.recordOutput(format)
}

// trackChanges records one account for the whole command. A second
// registration must fail before it can start any further changes.
func (state *interruptState) trackChanges(reporter interruptReporter) error {
	if state == nil {
		return withCode(codeInternal, fmt.Errorf("cannot track changes without an interrupt handler. %s", commandline.BugReport))
	}
	if state.reporter != nil {
		return withCode(codeInternal, fmt.Errorf("a command tried to replace its interrupt report. %s", commandline.BugReport))
	}
	state.reporter = reporter
	return nil
}

// The signal goroutine reads only immutable advice and the atomic format.
// It never reads the live report.
func (state *interruptState) setForcedExitAdvice(advice string) {
	state.forcedAdvice.Store(&advice)
}

// resolveInterrupt runs on return from executeCommand. It preserves the
// signal status and any setup report even if a repair panics while stopping.
func (state *interruptState) resolveInterrupt(ctx context.Context, result *error) {
	crash := recover()
	cause := context.Cause(ctx)
	if cause == nil {
		if crash != nil {
			panic(crash) // Use run's normal panic diagnostic.
		}
		return
	}
	if crash != nil {
		// A panic payload can contain sensitive input.
		cause = fmt.Errorf("%w. An internal error occurred while stopping. %s", cause, commandline.BugReport)
	}
	*result = cause
	if state.reporter != nil {
		*result = state.reporter.interruptFailure(cause)
	}
}

type interruption struct{ status int }

func (e *interruption) Error() string { return "interrupted" }

// finishInterruptLine ends a terminal's echoed ^C before the diagnostic.
// Piped output must start directly with the report or error.
func finishInterruptLine(stderr io.Writer) {
	if file, ok := stderr.(interface{ Fd() uintptr }); ok && term.IsTerminal(int(file.Fd())) {
		fmt.Fprintln(stderr)
	}
}

// The first signal lets a repair stop safely. Keep listening in case it
// cannot stop and the user explicitly chooses an immediate exit.
func (state *interruptState) listen(stderr io.Writer) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(context.Background())
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-stop:
			return
		case sig := <-signals:
			status := commandline.ExitInterrupt
			if sig == syscall.SIGTERM {
				status = commandline.ExitTerminated
			}
			cancel(&interruption{status})
			select {
			case <-stop:
				return
			case second := <-signals:
				if !state.jsonOutput.Load() {
					if second == os.Interrupt {
						finishInterruptLine(stderr)
					}
					line := "prompt-jail: interrupted again"
					if advice := state.forcedAdvice.Load(); advice != nil && *advice != "" {
						line += ". " + *advice
					}
					fmt.Fprintln(stderr, terminal.Line(line))
				}
				os.Exit(status)
			}
		}
	}()
	return context.WithValue(ctx, interruptStateKey{}, state), func() {
		signal.Stop(signals)
		close(stop)
		<-done
		cancel(nil)
	}
}

// A terminal read or opening a named pipe can block even after the command
// is cancelled. Only offload reads, never repairs. The CLI exits on return
// from Main. If a read finishes first, propagate panics to run as usual.
func interruptibleRead(ctx context.Context, read func() ([]byte, error)) ([]byte, error) {
	if cause := context.Cause(ctx); cause != nil {
		return nil, cause
	}
	type response struct {
		value      []byte
		err        error
		panicValue any
	}
	done := make(chan response, 1)
	go func() {
		var r response
		defer func() { r.panicValue = recover(); done <- r }()
		r.value, r.err = read()
	}()
	select {
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	case r := <-done:
		if r.panicValue != nil {
			panic(r.panicValue)
		}
		return r.value, r.err
	}
}
