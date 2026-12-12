package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"

	"github.com/grauzone-labs/prompt-jail/internal/commandline"
	"github.com/grauzone-labs/prompt-jail/internal/terminal"
)

// The signal goroutine reads only atomic values. The command goroutine owns
// buildError, which preserves the account of repairs until publication.
type interruptState struct {
	jsonOutput   atomic.Bool
	forcedAdvice atomic.Pointer[string]
	buildError   func(error) error
}

type interruptStateKey struct{}

// Commands executed directly outside run have no signal listener.
func interruptStateFrom(ctx context.Context) *interruptState {
	state, _ := ctx.Value(interruptStateKey{}).(*interruptState)
	return state
}

// onInterrupt keeps one registration for the current command. A new call
// replaces it as setup moves from inspection to applying the plan. Only a
// graceful interrupt uses the callback, which can read live repair state.
// The signal goroutine gets immutable advice for a forced exit.
func onInterrupt(ctx context.Context, buildError func(error) error, forcedAdvice string) {
	if state := interruptStateFrom(ctx); state != nil {
		state.buildError = buildError
		state.forcedAdvice.Store(&forcedAdvice)
	}
}

// Once cobra has parsed the options, a forced exit must use the same
// format as the action, even if a flag value looked like --output.
func recordOutputFormat(ctx context.Context, format outputFormat) {
	if state := interruptStateFrom(ctx); state != nil {
		state.jsonOutput.Store(format == formatJSON)
	}
}

type interruption struct{ status int }

func (e *interruption) Error() string { return "interrupted" }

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
			case <-signals:
				if !state.jsonOutput.Load() {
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
