//go:build linux && !android && (amd64 || arm64)

package helper

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// state is the state of a service, as the helper reports it.
type state string

const (
	// stateRunning: the service's process runs.
	stateRunning state = "running"
	// stateStopped: the helper stopped the service on request. It is also
	// the state of a service before the helper has started it, which no
	// request can see: the helper starts every service before it answers.
	stateStopped state = "stopped"
	// stateExited: the service's process ended without a request to stop it.
	stateExited state = "exited"
	// stateFailed: the helper could not start the service.
	stateFailed state = "failed"
)

// status is what the helper reports about one service. It is the JSON form
// that the management endpoint answers with.
type status struct {
	Name  string `json:"name"`
	State state  `json:"state"`
	// PID is the ID of the service's process while the service runs.
	PID int `json:"pid,omitempty"`
	// ExitCode is the exit code of a process that ended by exiting. It is a
	// pointer so that the exit code 0 is reported, and no exit code is not.
	ExitCode *int `json:"exitCode,omitempty"`
	// Signal is the number of the signal that ended the process, such as 9
	// for SIGKILL. No signal has the number 0.
	Signal int `json:"signal,omitempty"`
	// Error says why a failed service could not be started.
	Error string `json:"error,omitempty"`
}

// service is one declared service and what became of it.
type service struct {
	declaration
	status status
	// run is the running process of the service, or nil.
	run *run
	// Concurrent starts share one set of checks and one result, even if
	// the service exits before both callers get their answers.
	pendingStart *startAttempt
	// previous points to the same group record as the ID index in services.
	previous *processGroup
}

// processGroup tracks the remaining members after the leader was collected.
type processGroup struct {
	owner *service
	id    int
	empty chan struct{}
}

// startAttempt publishes one result to all overlapping start requests.
type startAttempt struct {
	done   chan struct{}
	result status
	err    error
}

// run is one run of a service: its process from the start until the helper
// has cleaned it up.
type run struct {
	started
	// stopRequested says that the helper asked the process to end.
	stopRequested bool
	// kill ends a process that does not end when asked to.
	kill *time.Timer
	// ended is closed when the helper has cleaned up the process.
	ended chan struct{}
	// final is the state of the service when this run ended. It is written
	// before ended is closed and not changed afterwards.
	final status
}

// services holds the declared services. It starts and stops them, and it
// cleans up every child process of the helper that has ended, whether it
// belongs to a service or not.
//
// One lock guards everything, and it is held whenever a process is started,
// signalled or cleaned up. That closes three races. A process cannot end
// and be cleaned up before the helper has noted its ID. The helper never
// signals a process it has already cleaned up, whose ID the system may have
// given to another process by then. And cleanUp cannot take a process away
// from Go: when starting a process fails half-way, Go itself waits for the
// end of the process it had begun, inside os.StartProcess.
//
// A start uses the lock in three steps:
//  1. Wait for a stopping run, unlocking while it ends. Under the lock,
//     reserve the next start or join the one already in progress.
//  2. Without the lock, wait for the old group and check the new program
//     and account. Reaping, stop timers and other requests can proceed.
//  3. Under the lock, check for shutdown, launch and publish one result.
//
// The helper must not wait for output or the service to run under the lock.
// Log lines go to a sink that never waits (output.go), and processes start
// through a launcher before switching to the service's user (launch.go).
//
// cleanUp cleans up every child process of the helper, not only those of
// services. Code in the helper that starts a process and waits for it
// itself, as the package os/exec does, would lose it to cleanUp. Nothing
// but services starts processes so far; before other code does, it needs a
// way to register a process here, as startLocked does for a service.
type services struct {
	mu    sync.Mutex
	check programCheck
	// declared are the services in the order of the services file.
	declared []*service
	// running maps the process ID of every running service to the service.
	running map[int]*service
	// draining maps the IDs of groups whose leaders have been collected
	// to the remaining groups. Only a new start waits for one of them.
	draining map[int]*processGroup
	// Closing this channel also wakes starts waiting for a previous run.
	closing chan struct{}
	// stopTimeout is how long a process may take to end after SIGTERM,
	// before the helper kills it. It also bounds the separate wait for
	// the previous process group on a new start.
	stopTimeout time.Duration
	// output are the writing ends of the two pipes that the services write
	// their stdout and their stderr to.
	output [2]*os.File
	log    func(format string, args ...any)
}

// newServices creates the service table before the helper reads its file.
func newServices(stopTimeout time.Duration, log func(string, ...any)) *services {
	return &services{
		check:       checkProgram,
		closing:     make(chan struct{}),
		draining:    make(map[int]*processGroup),
		running:     map[int]*service{},
		stopTimeout: stopTimeout,
		log:         log,
	}
}

// readDeclarations fills the service table once, before any requests or signals.
func (s *services) readDeclarations(file string) error {
	declarations, err := loadServices(file)
	if err != nil {
		return err
	}
	for _, declared := range declarations {
		s.declare(declared)
	}
	return nil
}

// declare adds a service in its initial state, before the first launch.
func (s *services) declare(d declaration) *service {
	entry := &service{declaration: d, status: status{Name: d.Name, State: stateStopped}}
	s.declared = append(s.declared, entry)
	return entry
}

// errUnknownService is the answer to a request that names a service which
// is not declared.
var errUnknownService = errors.New("no such service")

// errShuttingDown is the answer to a request to start a service while the
// helper is shutting down.
var errShuttingDown = errors.New("the helper is shutting down")

// find returns the declared service of that name. Declarations never change.
func (s *services) find(name string) (*service, error) {
	for _, service := range s.declared {
		if service.Name == name {
			return service, nil
		}
	}
	return nil, errUnknownService
}

// start starts the service of that name, unless it runs already.
func (s *services) start(name string) (status, error) {
	service, err := s.find(name)
	if err != nil {
		return status{}, err
	}
	return s.startService(service)
}

// shuttingDown reports whether the helper has stopped accepting starts.
func (s *services) shuttingDown() bool {
	select {
	case <-s.closing:
		return true
	default:
		return false
	}
}

// startService is shared by initial startup and management requests.
// No call releases a lock held by its caller. See services for the steps.
func (s *services) startService(service *service) (status, error) {
	s.mu.Lock()
	for service.run != nil && service.run.stopRequested && !s.shuttingDown() {
		ended := service.run.ended
		s.mu.Unlock()
		select {
		case <-ended:
		case <-s.closing:
		}
		s.mu.Lock()
	}
	if s.shuttingDown() {
		s.mu.Unlock()
		return status{}, errShuttingDown
	}
	if service.run != nil {
		current := service.status
		s.mu.Unlock()
		return current, nil
	}
	if pending := service.pendingStart; pending != nil {
		s.mu.Unlock()
		select {
		case <-pending.done:
			return pending.result, pending.err
		case <-s.closing:
			return status{}, errShuttingDown
		}
	}

	attempt := &startAttempt{done: make(chan struct{})}
	service.pendingStart = attempt
	group := s.previousGroupLocked(service)
	s.mu.Unlock()

	prepared, err := s.prepareStart(service.declaration, group)

	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.shuttingDown():
		attempt.err = errShuttingDown
	case err != nil:
		attempt.result, attempt.err = s.failedStartLocked(service, err)
	default:
		attempt.result, attempt.err = s.startLocked(service, prepared)
	}
	service.pendingStart = nil
	close(attempt.done)
	return attempt.result, attempt.err
}

// prepareStart waits and checks the program without holding mu. On
// timeout, take mu briefly to retire a group that emptied without
// a child exit the helper could observe.
func (s *services) prepareStart(service declaration, group *processGroup) (preparedProcess, error) {
	if group != nil {
		select {
		case <-group.empty:
		case <-s.closing:
			return preparedProcess{}, errShuttingDown
		case <-time.After(s.stopTimeout):
			s.mu.Lock()
			remaining := s.previousGroupLocked(group.owner)
			s.mu.Unlock()
			if remaining != nil {
				return preparedProcess{}, fmt.Errorf("processes of the previous run are still running in group %d after %v", group.id, s.stopTimeout)
			}
		}
	}
	if s.shuttingDown() {
		return preparedProcess{}, errShuttingDown
	}
	return prepareProcess(service, s.check)
}

// failedStartLocked reports the same cause to the caller, list and log.
func (s *services) failedStartLocked(service *service, err error) (status, error) {
	service.status = status{Name: service.Name, State: stateFailed, Error: err.Error()}
	s.log("service %q could not be started: %v", service.Name, err)
	return service.status, err
}

// startLocked starts the process of a service that does not run. The
// caller holds the lock.
//
// A service runs from here on, although its process is still the launcher.
// If the launcher cannot turn into the program, cleanUpOne finds out and
// reports the service as failed.
func (s *services) startLocked(service *service, prepared preparedProcess) (status, error) {
	process, err := prepared.startProcess(s.output)
	if err != nil {
		return s.failedStartLocked(service, err)
	}
	service.status = status{Name: service.Name, State: stateRunning, PID: process.pid}
	service.run = &run{started: process, ended: make(chan struct{})}
	// A new leader proves that Linux has released this number, even if
	// another parent collected the last member of the previous group.
	if old := s.draining[process.pid]; old != nil {
		s.releaseGroupLocked(old)
	}
	s.running[process.pid] = service
	s.log("starting service %q as process %d", service.Name, process.pid)
	return service.status, nil
}

// stop stops the service of that name, if it runs, waits until its process
// has ended, and returns the state in which that left the service. For a
// service that does not run, it returns the state the service is in.
func (s *services) stop(name string) (status, error) {
	s.mu.Lock()
	service, err := s.find(name)
	if err != nil {
		s.mu.Unlock()
		return status{}, err
	}
	stopping, unchanged := s.stopLocked(service), service.status
	s.mu.Unlock()
	if stopping == nil {
		return unchanged, nil
	}
	<-stopping.ended
	// Not the state of the service now: a request to start the service may
	// have been waiting for the same end and have started it again.
	return stopping.final, nil
}

// shutDown marks the helper as closing, logs the stop signal, then stops
// every running service and waits for its process to end.
func (s *services) shutDown(sig syscall.Signal) {
	s.mu.Lock()
	if !s.shuttingDown() {
		close(s.closing)
	}
	s.log("received %s", signalName(int(sig)))
	s.log("stopping the services")
	var stopping []*run
	for _, service := range s.declared {
		if run := s.stopLocked(service); run != nil {
			stopping = append(stopping, run)
		}
	}
	s.mu.Unlock()
	for _, run := range stopping {
		<-run.ended
	}
}

// stopLocked asks the process of a running service to end and returns its
// run, or nil for a service that does not run. The process gets SIGTERM. If
// it still runs when the stop timeout is over, the helper kills it together
// with its process group. The caller holds the lock.
func (s *services) stopLocked(service *service) *run {
	stopping := service.run
	if stopping == nil || stopping.stopRequested {
		return stopping
	}
	// The process may have ended by itself a moment ago, without being
	// cleaned up yet. The service then counts as stopped all the same: the
	// request arrived while it ran, and the exit code tells the rest.
	stopping.stopRequested = true
	s.log("stopping service %q: sending SIGTERM to process %d", service.Name, stopping.pid)
	s.signalLocked(service, syscall.SIGTERM)
	stopping.kill = time.AfterFunc(s.stopTimeout, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		// Still the same run: the process has not been cleaned up, so its
		// ID and its process group are still its own.
		if service.run != stopping {
			return
		}
		s.log("service %q did not end within %v after SIGTERM: sending SIGKILL", service.Name, s.stopTimeout)
		// A negative ID makes Kill signal the service's process group.
		if err := syscall.Kill(-stopping.pid, syscall.SIGKILL); err != nil {
			s.log("service %q: SIGKILL: %v", service.Name, err)
		}
	})
	return stopping
}

// passOn sends a signal that the helper received to the process of every
// running service.
func (s *services) passOn(sig syscall.Signal) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, service := range s.declared {
		if service.run != nil {
			s.signalLocked(service, sig)
		}
	}
}

// signalLocked sends a signal to the process of a running service. The
// caller holds the lock.
func (s *services) signalLocked(service *service, sig syscall.Signal) {
	if err := syscall.Kill(service.run.pid, sig); err != nil {
		s.log("service %q: %s: %v", service.Name, signalName(int(sig)), err)
	}
}

// watchChildren runs for the lifetime of the helper. One queued signal
// suffices because cleanUp collects all the children that have ended.
func (s *services) watchChildren() {
	childEnded := make(chan os.Signal, 1)
	signal.Notify(childEnded, syscall.SIGCHLD)
	go func() {
		for range childEnded {
			s.cleanUp()
		}
	}()
}

// cleanUp cleans up every child process that has ended. A process that has
// ended stays behind as an entry in the process table, a "zombie", until
// its parent has asked for its result; nothing else can remove it. The
// children of the helper are the processes of its services and, because
// the helper is the first process, every process in the agent container
// whose own parent has ended.
func (s *services) cleanUp() {
	for s.cleanUpOne() {
	}
}

// cleanUpOne cleans up one child process that has ended, and reports
// whether it found one.
func (s *services) cleanUpOne() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	pid, _ := endedChild(unix.WNOHANG)
	if pid == 0 {
		return false
	}
	service, isService := s.running[pid]
	var group int
	if isService {
		// Kill any processes left in the service's process group so they
		// do not keep running alongside a later start. The ended leader
		// holds its ID until Wait4 collects it, so the ID cannot refer to
		// a different group here. The group may already be empty.
		syscall.Kill(-pid, syscall.SIGKILL)
	} else if len(s.draining) != 0 {
		// This adopted child might be the last member of a group. Read
		// its group before Wait4 removes the child's process table entry.
		// Only that group's waiter needs a check after collection.
		group, _ = syscall.Getpgid(pid)
	}
	// Ask for the result of exactly this process. That removes its entry.
	var result syscall.WaitStatus
	_, err := syscall.Wait4(pid, &result, 0, nil)
	for errors.Is(err, syscall.EINTR) { // interrupted: ask again
		_, err = syscall.Wait4(pid, &result, 0, nil)
	}
	if !isService {
		if old := s.draining[group]; old != nil && groupGone(group) {
			s.releaseGroupLocked(old)
		}
		return true
	}
	delete(s.running, pid)
	if !groupGone(pid) {
		s.rememberGroupLocked(service, pid)
	}
	ended := service.run
	service.run = nil
	if ended.kill != nil {
		ended.kill.Stop()
	}
	service.status = status{Name: service.Name, State: stateExited}
	if ended.stopRequested {
		service.status.State = stateStopped
	}
	problem := ended.launchProblem()
	switch {
	case problem != "":
		// The process never became the service's program.
		service.status = status{Name: service.Name, State: stateFailed, Error: problem}
		s.log("service %q could not be started: %s", service.Name, problem)
	case err != nil:
		s.log("service %q ended; its result is lost: %v", service.Name, err)
	case result.Signaled():
		service.status.Signal = int(result.Signal())
		s.log("service %q was ended by %s", service.Name, signalName(service.status.Signal))
	default:
		code := result.ExitStatus()
		service.status.ExitCode = &code
		s.log("service %q ended with exit code %d", service.Name, code)
	}
	ended.final = service.status
	close(ended.ended)
	return true
}

// groupGone checks a group after its leader has been collected.
// A negative ID addresses a group. Signal zero asks whether it has any
// members without sending a signal. A permission error cannot establish
// that the group is empty, so in doubt we keep the start waiting.
func groupGone(id int) bool {
	if errors.Is(syscall.Kill(-id, 0), syscall.ESRCH) {
		return true
	}
	// A positive ID here names a single process. Linux reserves the
	// old leader's number while any group member remains. For example,
	// if process 42 exists again after we collected leader 42, its
	// original group must have emptied before Linux reused 42.
	_, err := syscall.Getpgid(id)
	numberReused := err == nil
	return numberReused
}

// rememberGroupLocked indexes one record two ways. A start knows the
// service, while reaping knows the group ID. Only this method and
// releaseGroupLocked change these links, both under mu.
func (s *services) rememberGroupLocked(owner *service, id int) {
	group := &processGroup{owner: owner, id: id, empty: make(chan struct{})}
	owner.previous = group
	s.draining[id] = group
}

// previousGroupLocked also catches groups emptied outside our reaping.
func (s *services) previousGroupLocked(owner *service) *processGroup {
	if group := owner.previous; group != nil && groupGone(group.id) {
		s.releaseGroupLocked(group)
	}
	return owner.previous
}

// releaseGroupLocked forgets the old group and wakes its waiting start.
func (s *services) releaseGroupLocked(group *processGroup) {
	group.owner.previous = nil
	delete(s.draining, group.id)
	close(group.empty)
}

// endedChild returns the ID of a child process that has ended and is not
// cleaned up yet. With WNOHANG it returns 0 if none is ready. It only
// looks, so the child keeps its ID until cleanUpOne has dealt with it.
func endedChild(flags int) (int, error) {
	for {
		var info unix.Siginfo
		// P_ALL: any child. WEXITED: one that has ended. WNOHANG: do not
		// wait for one. WNOWAIT: leave it as it is.
		err := unix.Waitid(unix.P_ALL, 0, &info, unix.WEXITED|unix.WNOWAIT|flags, nil)
		switch {
		case errors.Is(err, unix.EINTR): // interrupted: ask again
			continue
		case err != nil:
			return 0, err
		}
		// Linux leaves the ID at 0 when no child has ended.
		return int((*childInfo)(unsafe.Pointer(&info)).PID), nil
	}
}

// childInfo is the beginning of what Linux fills in about a child process,
// the C type siginfo_t as it is laid out for the signal SIGCHLD. The
// package unix gives the memory but not these fields, so endedChild reads
// them through this type; that is what it needs the package unsafe for.
//
// The empty array aligns the PID field on a pointer boundary. On Linux
// amd64 and arm64, the targets selected by the build constraints, this
// puts the PID at byte 16 as in siginfo_t. On Linux 386 and arm, both
// layouts put the PID at byte 12. Verify the siginfo_t layout before
// adding a target.
type childInfo struct {
	Signo int32
	Errno int32
	Code  int32
	_     [0]uintptr
	PID   int32
}

// list returns the state of every declared service, in the order of the
// services file.
func (s *services) list() []status {
	s.mu.Lock()
	defer s.mu.Unlock()
	listed := make([]status, 0, len(s.declared))
	for _, service := range s.declared {
		listed = append(listed, service.status)
	}
	return listed
}
