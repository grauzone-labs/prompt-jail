package main

import (
	"bytes"
	"io"
	"os"
	"sync"
	"time"
)

const stderrWriteTimeout = time.Second

// boundedStderr limits the wait for audit events and diagnostics on inherited
// stderr, which need not support SetWriteDeadline. After a timeout, at most
// one goroutine stays blocked in sink.Write until process exit. Later writes
// through this wrapper, including the shutdown diagnostic, fail immediately.
type boundedStderr struct {
	sink  io.Writer
	mu    sync.Mutex
	err   error
	timer *time.Timer
}

// withStderrDeadline returns a writer that bounds each wait for stderr.
// Reuse an existing wrapper so the final diagnostic sees any earlier failure.
func withStderrDeadline(stderr io.Writer) *boundedStderr {
	if bounded, ok := stderr.(*boundedStderr); ok {
		return bounded
	}
	return &boundedStderr{sink: stderr}
}

func (w *boundedStderr) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return 0, w.err
	}

	// Writes are serialized, so one timer covers the lifetime of the sink.
	if w.timer == nil {
		w.timer = time.NewTimer(stderrWriteTimeout)
	} else {
		w.timer.Reset(stderrWriteTimeout)
	}
	// The caller can reuse p as soon as the deadline expires.
	data := bytes.Clone(p)
	type result struct {
		n   int
		err error
	}
	done := make(chan result, 1)
	go func() {
		n, err := w.sink.Write(data)
		done <- result{n, err}
	}()
	select {
	case r := <-done:
		w.timer.Stop()
		w.err = r.err
		return r.n, r.err
	case <-w.timer.C:
		w.err = os.ErrDeadlineExceeded
		return 0, w.err
	}
}
