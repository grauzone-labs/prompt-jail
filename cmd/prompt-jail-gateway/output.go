package main

import (
	"bytes"
	"io"
	"os"
	"sync"
	"time"
)

const outputWriteTimeout = time.Second

// boundedOutput limits the wait for announcements, diagnostics and audit events
// on inherited streams, which need not support SetWriteDeadline. After a
// timeout, at most one goroutine per stream stays blocked in sink.Write
// until process exit. Later writes through this wrapper fail immediately.
type boundedOutput struct {
	sink  io.Writer
	mu    sync.Mutex
	err   error
	timer *time.Timer
}

// withOutputDeadline returns a writer that bounds each write to a stream.
// Reuse an existing wrapper so the final diagnostic sees any earlier failure.
func withOutputDeadline(stream io.Writer) *boundedOutput {
	if bounded, ok := stream.(*boundedOutput); ok {
		return bounded
	}
	return &boundedOutput{sink: stream}
}

func (w *boundedOutput) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return 0, w.err
	}

	// Writes are serialized, so one timer covers the lifetime of the sink.
	if w.timer == nil {
		w.timer = time.NewTimer(outputWriteTimeout)
	} else {
		w.timer.Reset(outputWriteTimeout)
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
