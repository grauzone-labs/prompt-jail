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
)

// The signal goroutine reads only jsonOutput. The command goroutine owns
// buildError, which preserves the account of repairs until publication.
type interruptState struct {
	jsonOutput atomic.Bool
	buildError func(error) error
}

type interruptStateKey struct{}

// Commands executed directly outside run have no signal listener.
func interruptStateFrom(ctx context.Context) *interruptState {
	state, _ := ctx.Value(interruptStateKey{}).(*interruptState)
	return state
}

func onInterrupt(ctx context.Context, buildError func(error) error) {
	if state := interruptStateFrom(ctx); state != nil {
		state.buildError = buildError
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
					fmt.Fprintln(stderr, "prompt-jail: interrupted again. If setup was running, a fix may be incomplete. "+
						`Wait for any installer to finish, then run "prompt-jail setup --backend <name> --dry-run" for the same backend before retrying.`)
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
