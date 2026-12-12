package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

// Only the command goroutine registers and reads this callback. It keeps
// the account of any changes until run commits the buffered result.
type interruptReport func(error) error
type interruptReportKey struct{}

func onInterrupt(ctx context.Context, report interruptReport) {
	if pending, ok := ctx.Value(interruptReportKey{}).(*interruptReport); ok {
		*pending = report
	}
}

type interruption struct{ status int }

func (e *interruption) Error() string { return "interrupted" }

// The first signal lets a repair stop safely. Keep listening in case it
// cannot stop and the user explicitly chooses an immediate exit.
func listenForInterrupts(stderr io.Writer, jsonOutput bool) (context.Context, func()) {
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
			status := 130
			if sig == syscall.SIGTERM {
				status = 143
			}
			cancel(&interruption{status})
			select {
			case <-stop:
				return
			case <-signals:
				if !jsonOutput {
					fmt.Fprintln(stderr, "prompt-jail: interrupted again. Exiting immediately.")
				}
				os.Exit(status)
			}
		}
	}()
	return ctx, func() {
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
