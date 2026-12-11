//go:build linux && !android && (amd64 || arm64)

package helper

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// A write to the output of the helper can wait without end: when the
// reader of a pipe has stopped reading, or when the output is a terminal on
// which output is paused, as Ctrl+S does. The helper must never wait for
// that. It logs while it holds the lock of its services, so it would stop
// answering requests, cleaning up processes and obeying signals.
//
// So nothing in the helper writes to its output directly once it works.
// Everything goes through a sink, which never makes the writer wait. And no
// service gets the output of the helper itself: a service writes into a
// pipe that the helper reads, so a service can neither pause the output of
// the helper nor be held up by another service that did.

// sink is an output of the helper that never makes a writer wait. It keeps
// what is written in a queue, and a goroutine of its own writes the queue
// to the real output. What does not fit into the queue is lost, and the
// sink says so once the output moves again.
type sink struct {
	to io.Writer
	// queue holds the pieces that wait to be written.
	queue chan []byte
	// lost counts the pieces that found the queue full.
	lost atomic.Int64
	// written is closed when flush asked for the end and everything that
	// was queued before is written.
	written chan struct{}
}

const (
	// sinkQueue is how many pieces a sink keeps. A piece is one line of the
	// helper or up to pipeBuffer bytes of the output of services.
	sinkQueue = 256
	// pipeBuffer is how many bytes of the output of services the helper
	// reads at a time.
	pipeBuffer = 16 << 10
	// flushTime is how long the helper waits, when it ends, for output that
	// is still on its way.
	flushTime = time.Second
)

// newSink starts a sink that writes to the given output.
func newSink(to io.Writer) *sink {
	s := &sink{to: to, queue: make(chan []byte, sinkQueue), written: make(chan struct{})}
	go func() {
		defer close(s.written)
		for piece := range s.queue {
			if lost := s.lost.Swap(0); lost > 0 {
				fmt.Fprintf(s.to, "prompt-jail-helper: %d pieces of output are missing here: they were written while nothing read the output\n", lost)
			}
			if piece == nil { // flush asks for the end
				return
			}
			s.to.Write(piece)
		}
	}()
	return s
}

// Write queues a copy of p and never waits. It reports success also for a
// piece that is lost: the writer cannot do anything about it.
func (s *sink) Write(p []byte) (int, error) {
	select {
	case s.queue <- append([]byte{}, p...):
	default:
		s.lost.Add(1)
	}
	return len(p), nil
}

// copyFrom queues everything that can be read from a pipe, until every
// process that writes to the pipe has closed it. It closes done then.
func (s *sink) copyFrom(pipe io.Reader, done chan<- struct{}) {
	defer close(done)
	buffer := make([]byte, pipeBuffer)
	for {
		n, err := pipe.Read(buffer)
		if n > 0 {
			s.Write(buffer[:n])
		}
		if err != nil {
			return
		}
	}
}

// flush waits a moment for what is queued to be written, and ends the
// sink: what is written to it afterwards is lost. The helper calls it when
// it ends.
func (s *sink) flush() {
	patience := time.After(flushTime)
	select {
	case s.queue <- nil: // the end, behind everything that is queued
	case <-patience:
		return
	}
	select {
	case <-s.written:
	case <-patience:
	}
}

// harmlessLine makes one line of text safe to print. What the helper prints
// can carry text that the helper did not write, such as a path from its
// command line, a message of the system or a request. A terminal obeys
// control characters in such text; harmlessLine replaces each with a
// visible escape like \x1b, a line break included, so that outside text can
// neither steer a terminal nor fake a second line.
//
// prompt-jail does the same for what it prints; see output.go in
// internal/cli.
func harmlessLine(s string) string {
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(&b, `\x%02x`, s[0]) // a byte that is not valid UTF-8
		case strconv.IsPrint(r):
			b.WriteRune(r)
		default:
			quoted := strconv.QuoteRuneToASCII(r) // such as '\x1b'
			b.WriteString(quoted[1 : len(quoted)-1])
		}
		s = s[size:]
	}
	return b.String()
}

// signalName returns the name of a signal, such as SIGTERM for 15.
func signalName(number int) string {
	if name := unix.SignalName(unix.Signal(number)); name != "" {
		return name
	}
	return "signal " + strconv.Itoa(number)
}
