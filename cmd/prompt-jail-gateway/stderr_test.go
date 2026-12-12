package main

import (
	"errors"
	"io"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/grauzone-labs/prompt-jail/internal/gateway"
)

func TestBlockedStderrTimesOutAndRejectsFurtherWrites(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reader, writer := io.Pipe()
		defer reader.Close()
		defer writer.Close()
		stderr := &boundedStderr{sink: writer}
		start := time.Now()
		event := []byte("{}\n")
		if n, err := stderr.Write(event); n != 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("blocked write = %d, %v, want timeout", n, err)
		}
		if elapsed := time.Since(start); elapsed != time.Second {
			t.Errorf("blocked write took %v, want one second", elapsed)
		}
		// The encoder may reuse its buffer once Write returns.
		event[0] = 'x'
		got := make([]byte, len(event))
		if _, err := io.ReadFull(reader, got); err != nil || string(got) != "{}\n" {
			t.Fatalf("late event = %q, %v, want original bytes", got, err)
		}
		// The gateway reports the audit failure on the same stream. A retry
		// would block on the pipe again and advance the virtual clock.
		before := time.Now()
		failure := &gateway.EgressAuditError{Err: os.ErrDeadlineExceeded}
		if code := reportGatewayFailure(stderr, failure); code != 1 || time.Since(before) != 0 {
			t.Errorf("failure report returned %d after %v, want exit code 1 immediately", code, time.Since(before))
		}
		if n, err := stderr.Write([]byte("stopped")); n != 0 || !errors.Is(err, os.ErrDeadlineExceeded) || time.Since(before) != 0 {
			t.Errorf("diagnostic write = %d, %v, want immediate failure", n, err)
		}
	})
}

type slowDiagnosticSink struct {
	delay time.Duration
}

func (s *slowDiagnosticSink) Write(p []byte) (int, error) {
	time.Sleep(s.delay)
	return len(p), nil
}

func TestStderrDeadlineRestartsForEachWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sink := &slowDiagnosticSink{delay: 750 * time.Millisecond}
		stderr := &boundedStderr{sink: sink}
		for range 2 {
			if n, err := stderr.Write([]byte("ok")); n != 2 || err != nil {
				t.Fatalf("write within deadline = %d, %v, want success", n, err)
			}
		}
		sink.delay = 2 * time.Second
		defer time.Sleep(sink.delay) // Let the late write finish before the virtual clock stops.
		start := time.Now()
		if _, err := stderr.Write([]byte("slow")); !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("slow write = %v, want timeout", err)
		}
		if elapsed := time.Since(start); elapsed != time.Second {
			t.Errorf("last write took %v, want its own one-second deadline", elapsed)
		}
	})
}

func TestAuditFileFailureBoundsTheStderrDiagnostic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reader, writer := io.Pipe()
		defer reader.Close()
		defer writer.Close()
		// If the deadline regresses, close the reader so the test can report the delay.
		rescue := time.AfterFunc(5*time.Second, func() { reader.Close() })
		defer rescue.Stop()
		start := time.Now()
		code := reportGatewayFailure(writer, &gateway.EgressAuditError{Err: io.ErrShortWrite})
		if elapsed := time.Since(start); code != 1 || elapsed != time.Second {
			t.Fatalf("audit failure returned %d after %v, want exit code 1 after one second", code, elapsed)
		}
	})
}
