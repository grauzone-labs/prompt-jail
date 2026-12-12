//go:build linux && !android && (amd64 || arm64)

package helper

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// ForwardQueueSize lets the startup test exceed the actual queue capacity.
const ForwardQueueSize = forwardQueueSize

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
	if service.Name == p.name {
		close(p.Blocked)
		<-p.Release
	}
	return checkProgram(service)
}

// ReleaseForRestart releases the blocked check and lets the next run
// use the real program check without pausing a second time.
func (p *ProgramCheckPause) ReleaseForRestart() {
	<-p.Blocked
	p.name = ""
	close(p.Release)
}

// testServiceConfig uses the real program check by default and collects
// complete log lines from the signal loop and the services.
func testServiceConfig(timeout time.Duration, output io.Writer) serviceConfig {
	var mu sync.Mutex
	log := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		fmt.Fprintf(output, format+"\n", args...)
	}
	return serviceConfig{stopTimeout: timeout, log: log, check: checkProgram}
}

// RunWithBlockedCheck runs the helper at the startup signal boundary.
func RunWithBlockedCheck(file, key string, pause *ProgramCheckPause, output io.Writer) error {
	parsed := options{servicesFile: file, managementListen: "127.0.0.1:0", managementKeyFile: key, stopTimeout: 3 * time.Second}
	config := testServiceConfig(parsed.stopTimeout, output)
	config.check = pause.check
	return runHelper(parsed, [2]*sink{newSink(io.Discard), newSink(io.Discard)}, config)
}

// ServiceHarness lets a test make real requests while controlling reaping.
// Use it only in a dedicated process: it assumes the helper's duties.
type ServiceHarness struct {
	s   *services
	Log strings.Builder
}

// NewServiceHarness loads the same file the helper reads on startup.
func NewServiceHarness(t *testing.T, file string, timeout time.Duration, pause *ProgramCheckPause) *ServiceHarness {
	t.Helper()
	if err := adoptOrphans(); err != nil {
		t.Fatal(err)
	}
	declared, err := loadServices(file)
	if err != nil {
		t.Fatal(err)
	}
	h := new(ServiceHarness)
	config := testServiceConfig(timeout, &h.Log)
	if pause != nil {
		config.check = pause.check
	}
	h.s = newServices(declared, [2]*os.File{os.Stdout, os.Stderr}, config)
	return h
}

// LaunchFirstAtStartup runs the first startup step without the signal loop.
func (h *ServiceHarness) LaunchFirstAtStartup() error {
	return launchAtStartup(h.s, h.s.declared[0], os.Stderr)
}

// Request returns the same three results as the management endpoint.
func (h *ServiceHarness) Request(line string) (string, string, int) {
	a := h.s.answerRequest(line)
	return a.stdout, a.stderr, a.exitStatus
}

// HoldWaitingStop delays just the stop's wakeup. Call after synctest.Wait
// has parked the stop on done and while the program check is still paused.
// The start publishes normally to a fresh channel. Closing the original
// channel after publication lets the stop resume at a point we control.
func (h *ServiceHarness) HoldWaitingStop(t *testing.T, name string) func() {
	t.Helper()
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	service, err := h.s.find(name)
	if err != nil {
		t.Fatal(err)
	}
	pending := service.pendingStart
	if pending == nil || !pending.checking {
		t.Fatal("expected a start blocked in its program check")
	}
	held := pending.done
	pending.done = make(chan struct{})
	return func() { close(held) }
}

// ShutDown simulates receipt of a stop signal.
func (h *ServiceHarness) ShutDown() { h.s.shutDown(syscall.SIGTERM) }

// WatchChildren lets SIGCHLD drive reaping instead of the test.
func (h *ServiceHarness) WatchChildren() { h.s.watchChildren() }

// WaitForChild leaves the process and its group intact for the helper.
func (h *ServiceHarness) WaitForChild(t *testing.T) {
	t.Helper()
	// Wait without collecting. The helper must still see the child in
	// its own non-blocking check, just as it would after SIGCHLD.
	var info unix.Siginfo
	for {
		err := unix.Waitid(unix.P_ALL, 0, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		return
	}
}

// ReapChild waits for one exit and lets the helper collect it.
func (h *ServiceHarness) ReapChild(t *testing.T) {
	t.Helper()
	h.WaitForChild(t)
	if !h.s.cleanUpOne() {
		t.Fatal("the helper did not collect the child")
	}
}

// RememberGroup simulates an old group record surviving until ID reuse.
// The returned channel closes when the helper retires the record.
func (h *ServiceHarness) RememberGroup(t *testing.T, name string, id int) <-chan struct{} {
	t.Helper()
	owner, err := h.s.find(name)
	if err != nil {
		t.Fatal(err)
	}
	return h.s.rememberGroupForTest(owner, id)
}

func (s *services) rememberGroupForTest(owner *service, id int) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Simulate a kernel without pidfd_open.
	s.draining.remember(owner, numericGroup(id, unix.ENOSYS))
	return owner.previous.empty
}

// RunWithBrokenCheck simulates an internal bug during the first launch.
func RunWithBrokenCheck(file string, stderr io.Writer) error {
	parsed := options{servicesFile: file, stopTimeout: time.Second}
	config := testServiceConfig(parsed.stopTimeout, io.Discard)
	config.check = func(declaration) error { panic("made-up bug") }
	return runHelper(parsed, [2]*sink{newSink(io.Discard), newSink(stderr)}, config)
}

// ReuseGroupNumber makes numeric lookups for the previous group find a
// different group, without waiting for the kernel's PID counter to wrap.
func (h *ServiceHarness) ReuseGroupNumber(t *testing.T, old, replacement int) {
	t.Helper()
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	group := h.s.draining[old]
	if group == nil {
		t.Fatal("old group was not tracked")
	}
	delete(h.s.draining, old)
	group.id = replacement
	h.s.draining[replacement] = group
}

// groupChild stays in the group as a zombie until the test calls Wait.
// A zero group ID creates a new group led by this child.
func groupChild(t *testing.T, group int) *exec.Cmd {
	t.Helper()
	child := exec.Command(os.Args[0], "-test.run=^$")
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: group}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if child.ProcessState == nil {
			child.Wait()
		}
	})
	return child
}

// GroupProbeAvailable checks the kernel independently so that a broken
// openGroup cannot cause its own test to skip.
func GroupProbeAvailable(t *testing.T) bool {
	t.Helper()
	leader := groupChild(t, 0)
	defer leader.Wait()
	fd, err := unix.PidfdOpen(leader.Process.Pid, 0)
	if err == nil {
		defer unix.Close(fd)
		err = unix.PidfdSendSignal(fd, 0, nil, unix.PIDFD_SIGNAL_PROCESS_GROUP)
	}
	switch {
	case err == nil:
		return true
	case errors.Is(err, unix.ENOSYS), errors.Is(err, unix.EINVAL), errors.Is(err, unix.EPERM), errors.Is(err, unix.EACCES):
		t.Logf("group probe unavailable: %v", err)
		return false
	default:
		t.Fatal(err)
		return false
	}
}

// RequireGroupProbe lets local runs skip tests that need group probes.
// CI requires the probe so a runner change cannot silently drop coverage.
func RequireGroupProbe(t *testing.T) {
	t.Helper()
	if !GroupProbeAvailable(t) {
		const reason = "kernel or container does not allow group checks via pidfd"
		const requireGroupProbe = "PROMPT_JAIL_TEST_REQUIRE_GROUP_PROBE"
		if os.Getenv(requireGroupProbe) == "1" {
			t.Fatal(reason)
		}
		t.Skip(reason)
	}
}
