//go:build linux && !android && (amd64 || arm64)

package helper

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// ProgramCheckPause holds one service's program check open. Each test
// releases it once. A duplicate launch would try to close Blocked twice.
type ProgramCheckPause struct {
	name    string
	Blocked chan struct{}
	Release chan struct{}
}

// NewProgramCheckPause selects the service by name, regardless of launch order.
func NewProgramCheckPause(name string) *ProgramCheckPause {
	return &ProgramCheckPause{name: name, Blocked: make(chan struct{}), Release: make(chan struct{})}
}

func (p *ProgramCheckPause) check(service declaration) error {
	if p != nil && service.Name == p.name {
		close(p.Blocked)
		<-p.Release
	}
	return checkProgram(service)
}

// testLog collects complete lines from the signal loop and the services.
func testLog(output io.Writer) func(string, ...any) {
	var mu sync.Mutex
	return func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		fmt.Fprintf(output, format+"\n", args...)
	}
}

// RunWithBlockedCheck runs the helper at the startup signal boundary.
func RunWithBlockedCheck(file, key string, pause *ProgramCheckPause, output io.Writer) error {
	parsed := options{servicesFile: file, managementListen: "127.0.0.1:0", managementKeyFile: key, stopTimeout: 3 * time.Second}
	return runHelper(parsed, [2]*sink{newSink(io.Discard), newSink(io.Discard)}, testLog(output), pause.check)
}

// TestServices lets a test make real requests while controlling reaping.
// Use it only in a dedicated process: it assumes the helper's duties.
type TestServices struct {
	s   *services
	Log strings.Builder
}

// NewTestServices loads the same file the helper reads on startup.
func NewTestServices(t *testing.T, file string, timeout time.Duration, pause *ProgramCheckPause) *TestServices {
	t.Helper()
	if err := adoptOrphans(); err != nil {
		t.Fatal(err)
	}
	declared, err := loadServices(file)
	if err != nil {
		t.Fatal(err)
	}
	h := new(TestServices)
	h.s = newServices(declared, timeout, [2]*os.File{os.Stdout, os.Stderr}, testLog(&h.Log), pause.check)
	return h
}

// Request returns the same three results as the management endpoint.
func (h *TestServices) Request(line string) (string, string, int) {
	a := h.s.answerRequest(line)
	return a.stdout, a.stderr, a.exitStatus
}

// ShutDown simulates receipt of a stop signal.
func (h *TestServices) ShutDown() { h.s.shutDown(syscall.SIGTERM) }

// WatchChildren lets SIGCHLD drive reaping instead of the test.
func (h *TestServices) WatchChildren() { h.s.watchChildren() }

// ReapChild waits for one exit and lets the helper collect it.
func (h *TestServices) ReapChild(t *testing.T) {
	t.Helper()
	var info unix.Siginfo
	for {
		err := unix.Waitid(unix.P_ALL, 0, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		break
	}
	if !h.s.cleanUpOne() {
		t.Fatal("the helper did not collect the child")
	}
}
