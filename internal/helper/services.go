//go:build linux && !android && (amd64 || arm64)

package helper

import (
	"errors"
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
	// stateStopped: the helper stopped the service or cancelled its restart.
	// It is also the initial state, before the helper accepts requests.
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

// startAttempt publishes one result to all overlapping start requests.
// A stop can cancel the restart wait until the account and program
// checks begin. Only the holder of services.mu may publish a result.
type startAttempt struct {
	checking bool
	done     chan struct{}
	result   status
	err      error
	// A stop waiting for the checks targets only the run this start launched.
	launched *run
}

// wait returns the shared result or reports that shutdown interrupted the start.
func (a *startAttempt) wait(closing <-chan struct{}) (status, error) {
	select {
	case <-a.done:
	case <-closing:
		// If both channels are closed, the result was published before
		// shutdown or already reports shutdown. It wins either way.
		select {
		case <-a.done:
		default:
			return status{}, errShuttingDown
		}
	}
	return a.result, a.err
}

// run is one run of a service: its process from the start until the helper
// has cleaned it up.
type run struct {
	started
	name string // service name for log messages about this run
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

// hasEnded reports whether the helper has collected this run. Check under
// mu before signalling it, as another process may now have the same PID.
func (r *run) hasEnded() bool {
	select {
	case <-r.ended:
		return true
	default:
		return false
	}
}

// serviceConfig is fixed for the lifetime of the helper. stopTimeout
// limits the wait after SIGTERM and the separate wait for an old group.
type serviceConfig struct {
	stopTimeout time.Duration
	log         func(string, ...any)
	check       programCheck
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
//  2. If the previous group still has members, unlock and wait. A stop
//     can cancel the reservation and wake all callers here. Recheck
//     the group under the lock at the deadline. Once the group is gone,
//     run the account and program checks without the lock.
//  3. Under the lock, check for shutdown, launch and publish one result.
//
// Reaping, stop timers and other requests can proceed during both waits
// and the checks.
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
	serviceConfig
	mu sync.Mutex
	// declared are the services in the order of the services file.
	declared []*service
	// running maps the process ID of every running service to the service.
	running map[int]*service
	// draining maps the IDs of groups whose leaders have been collected
	// to the remaining groups. Only a new start waits for one of them.
	draining processGroups
	// Under mu, log each distinct combination of fallback kind and
	// system call error once across all services.
	reportedFallbacks map[string]bool
	// Closing this channel also wakes starts waiting for a previous run.
	closing chan struct{}
	// output holds the writing ends of the pipes for stdout and stderr.
	output [2]*os.File
}

// newServices builds the complete table before the first launch or request.
func newServices(declarations []declaration, output [2]*os.File, config serviceConfig) *services {
	s := &services{
		serviceConfig: config,
		output:        output,
		closing:       make(chan struct{}),
		draining:      make(processGroups),
		running:       make(map[int]*service),
	}
	for _, d := range declarations {
		s.declared = append(s.declared, &service{
			declaration: d,
			status:      status{Name: d.Name, State: stateStopped},
		})
	}
	return s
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
// Keep the reservation while waiting for the old group and checking the
// account and program. Neither the waits nor the checks hold mu.
func (s *services) startService(service *service) (status, error) {
	s.mu.Lock()
	// Both wait methods drop mu while blocked and return with it held.
	s.waitForStoppingRun(service)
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
		return pending.wait(s.closing)
	}

	attempt := &startAttempt{done: make(chan struct{})}
	service.pendingStart = attempt
	defer s.mu.Unlock()
	defer service.finishStart(attempt)
	if !s.waitForPreviousGroup(service, attempt) {
		// A stop already published the cancellation.
		return status{}, attempt.err
	}

	var prepared preparedProcess
	var err error
	if service.previous == nil && !s.shuttingDown() {
		attempt.checking = true
		prepared, err = s.checkWithoutLock(service.declaration)
	}

	switch {
	case s.shuttingDown():
		attempt.err = errShuttingDown
	case service.previous != nil:
		timeout := service.previous.timeoutError(s.stopTimeout)
		attempt.result, attempt.err = s.failedStartLocked(service, timeout)
	case err != nil:
		attempt.result, attempt.err = s.failedStartLocked(service, err)
	default:
		attempt.result, attempt.err = s.startLocked(service, attempt, prepared)
	}
	return attempt.result, attempt.err
}

// finishStart publishes the result under mu, even on panic. A bug must
// reach the endpoint or startup handler without stranding joined callers
// or preventing a later retry.
func (service *service) finishStart(attempt *startAttempt) {
	if service.pendingStart != attempt {
		// A stop published this attempt. Leave any later start alone.
		return
	}
	defer service.publishStart(attempt)
	if cause := recover(); cause != nil {
		attempt.err = errors.New("internal error starting the service")
		if service.run == nil {
			service.status = status{Name: service.Name, State: stateFailed, Error: attempt.err.Error()}
		}
		attempt.result = service.status
		panic(cause)
	}
}

// publishStart releases the reservation and wakes all callers under mu.
func (service *service) publishStart(attempt *startAttempt) {
	service.pendingStart = nil
	close(attempt.done)
}

// checkWithoutLock enters and returns with mu held. Reacquire it even
// on panic so the deferred cleanup can safely release the reservation.
func (s *services) checkWithoutLock(d declaration) (preparedProcess, error) {
	s.mu.Unlock()
	defer s.mu.Lock()
	return prepareProcess(d, s.check)
}

// waitForStoppingRun enters and returns with mu held. It releases mu
// while waiting for the service's process to end or for shutdown. Other
// starts may have won the lock first, so inspect the current run again.
func (s *services) waitForStoppingRun(service *service) {
	for service.run != nil && service.run.stopRequested && !s.shuttingDown() {
		ended := service.run.ended
		s.mu.Unlock()
		select {
		case <-ended:
		case <-s.closing:
		}
		s.mu.Lock()
	}
}

// waitForPreviousGroup enters and returns with mu held, releasing it
// while blocked. It reports whether the caller still owns the start.
func (s *services) waitForPreviousGroup(service *service, attempt *startAttempt) bool {
	s.releaseIfGone(service)
	if group := service.previous; group != nil {
		s.mu.Unlock()
		select {
		case <-group.empty:
		case <-attempt.done:
		case <-s.closing:
		case <-time.After(s.stopTimeout):
		}
		s.mu.Lock()
		// A stop can race with any wakeup. A later start may even
		// have reserved the service again by the time we regain mu.
		if service.pendingStart != attempt {
			return false
		}
		// At the deadline another parent may have collected the last
		// member without the helper receiving a child exit.
		s.releaseIfGone(service)
	}
	return true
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
func (s *services) startLocked(service *service, attempt *startAttempt, prepared preparedProcess) (status, error) {
	process, err := prepared.startProcess(s.output)
	if err != nil {
		return s.failedStartLocked(service, err)
	}
	service.recordLaunch(attempt, process)
	// A new leader proves that Linux has released this number, even if
	// another parent collected the last member of the previous group.
	s.draining.releaseReusedID(process.pid)
	s.running[process.pid] = service
	s.log("starting service %q as process %d", service.Name, process.pid)
	return service.status, nil
}

// recordLaunch binds the newly created run to both the service and its
// pending start under mu. A waiting stop keeps that exact run even if a
// successor has replaced it by the time the stop resumes.
func (service *service) recordLaunch(attempt *startAttempt, process started) {
	launched := &run{name: service.Name, started: process, ended: make(chan struct{})}
	attempt.launched = launched
	service.run = launched
	service.status = status{Name: service.Name, State: stateRunning, PID: process.pid}
}

// stop stops a running service and returns its final state. A stop during
// the account and program checks waits without a deadline for that start
// to finish or for shutdown to begin. During the restart wait, a stop
// cancels the start without waiting for the group to empty.
func (s *services) stop(name string) (status, error) {
	s.mu.Lock()
	service, err := s.find(name)
	if err != nil {
		s.mu.Unlock()
		return status{}, err
	}
	target, reply := service.run, service.status
	pending := service.pendingStart
	switch {
	case pending == nil || s.shuttingDown():
		// Shutdown already interrupts all pending starts.
	case pending.checking:
		// The service may already have restarted again when we regain
		// mu. Use only the run and result published by this attempt.
		s.mu.Unlock()
		result, err := pending.wait(s.closing)
		if errors.Is(err, errShuttingDown) {
			// Shutdown barred this launch, leaving the earlier state intact.
			return reply, nil
		}
		// Closing done publishes launched before this read, even without mu.
		if pending.launched == nil {
			return result, nil
		}
		target = pending.launched
		s.mu.Lock()
	default:
		// Keep the old group's record and any exit code or signal.
		// A cancelled retry clears the previous timeout error.
		pending.err = errors.New("cancelled by service stop")
		service.status.State = stateStopped
		service.status.Error = ""
		service.publishStart(pending)
		s.log("service %q could not be started: %v", service.Name, pending.err)
		reply = service.status
	}
	s.stopLocked(target)
	s.mu.Unlock()
	if target == nil {
		return reply, nil
	}
	<-target.ended
	return target.final, nil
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
		if run := service.run; run != nil {
			s.stopLocked(run)
			stopping = append(stopping, run)
		}
	}
	s.mu.Unlock()
	for _, run := range stopping {
		<-run.ended
	}
}

// stopLocked asks one run to end. If it still runs after the stop
// timeout, the helper kills its process group. The caller holds mu.
func (s *services) stopLocked(stopping *run) {
	if stopping == nil || stopping.stopRequested || stopping.hasEnded() {
		return
	}
	// The process may have ended by itself a moment ago, without being
	// cleaned up yet. The service then counts as stopped all the same: the
	// request arrived while it ran, and the exit code tells the rest.
	stopping.stopRequested = true
	s.log("stopping service %q: sending SIGTERM to process %d", stopping.name, stopping.pid)
	s.signalLocked(stopping, syscall.SIGTERM)
	stopping.kill = time.AfterFunc(s.stopTimeout, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if stopping.hasEnded() {
			return
		}
		s.log("service %q did not end within %v after SIGTERM: sending SIGKILL", stopping.name, s.stopTimeout)
		// A negative ID makes Kill signal the service's process group.
		if err := syscall.Kill(-stopping.pid, syscall.SIGKILL); err != nil {
			s.log("service %q: SIGKILL: %v", stopping.name, err)
		}
	})
}

// passOn sends a signal that the helper received to the process of every
// running service.
func (s *services) passOn(sig syscall.Signal) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, service := range s.declared {
		if service.run != nil {
			s.signalLocked(service.run, sig)
		}
	}
}

// signalLocked sends a signal to the process of a running service. The
// caller holds the lock.
func (s *services) signalLocked(target *run, sig syscall.Signal) {
	if err := syscall.Kill(target.pid, sig); err != nil {
		s.log("service %q: %s: %v", target.name, signalName(int(sig)), err)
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
	pid := endedChild()
	if pid == 0 {
		return false
	}
	service, isService := s.running[pid]
	var groupID int
	var group *groupHandle
	if isService {
		// Kill any processes left in the service's process group so they
		// do not keep running alongside a later start. The ended leader
		// holds its ID until Wait4 collects it, so the ID cannot refer to
		// a different group here. The group may already be empty.
		syscall.Kill(-pid, syscall.SIGKILL)
		group = openGroup(pid)
	} else if len(s.draining) != 0 {
		// An adopted child may have reused an old leader's ID. Retire
		// that record, then read the child's group before Wait4 removes
		// its process table entry. A failed lookup leaves the deadline
		// check to detect an empty group.
		s.draining.releaseReusedID(pid)
		groupID, _ = syscall.Getpgid(pid)
	}
	// Ask for the result of exactly this process. That removes its entry.
	var result syscall.WaitStatus
	_, err := syscall.Wait4(pid, &result, 0, nil)
	for errors.Is(err, syscall.EINTR) { // interrupted: ask again
		_, err = syscall.Wait4(pid, &result, 0, nil)
	}
	if !isService {
		s.memberCollected(groupID)
		return true
	}
	delete(s.running, pid)
	s.leaderCollected(service, group)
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

// endedChild returns the ID of a child process that has ended and is not
// cleaned up yet, or 0 if there is none. It only looks: the process stays
// as it is, so that its ID stays its own until cleanUpOne has dealt with
// it.
func endedChild() int {
	for {
		var info unix.Siginfo
		// P_ALL: any child. WEXITED: one that has ended. WNOHANG: do not
		// wait for one. WNOWAIT: leave it as it is.
		err := unix.Waitid(unix.P_ALL, 0, &info, unix.WEXITED|unix.WNOHANG|unix.WNOWAIT, nil)
		switch {
		case errors.Is(err, unix.EINTR): // interrupted: ask again
			continue
		case err != nil: // the helper has no children
			return 0
		}
		// Linux leaves the ID at 0 when no child has ended.
		return int((*childInfo)(unsafe.Pointer(&info)).PID)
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
