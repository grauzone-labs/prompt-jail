//go:build linux && !android && (amd64 || arm64)

package helper

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/unix"
)

func oneService(t *testing.T, d declaration) *services {
	t.Helper()
	config := testServiceConfig(time.Minute, t.Output())
	return newServices([]declaration{d}, [2]*os.File{os.Stdout, os.Stderr}, config)
}

func TestRepeatedShutdownKeepsStartsClosed(t *testing.T) {
	s := oneService(t, declaration{Name: "database"})
	s.shutDown(syscall.SIGTERM)
	s.shutDown(syscall.SIGINT)
	if got := s.answerRequest("service start database"); got.exitStatus != 4 {
		t.Errorf("start after shutdown: %+v", got)
	}
}

// Simulate Linux reusing a collected leader's number. Waiting for the
// kernel to wrap its process IDs would make the test depend on load.
func TestReusedGroupNumberDoesNotDelayAStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		other := exec.Command(os.Args[0], "-test.run=^$")
		other.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := other.Start(); err != nil {
			t.Fatal(err)
		}
		defer other.Wait()
		account, err := user.Current()
		if err != nil {
			t.Fatal(err)
		}
		missing := t.TempDir() + "/missing"
		database := declaration{Name: "database", User: account.Username, Command: []string{missing}}
		s := oneService(t, database)
		owner := s.declared[0]
		s.rememberGroupForTest(owner, other.Process.Pid)
		then := time.Now()
		if got := s.answerRequest("service start database"); !strings.Contains(got.stderr, missing) || !time.Now().Equal(then) {
			t.Errorf("start should check the program without waiting for another group, got %+v after %v", got, time.Since(then))
		}
	})
}

func TestShutdownInterruptsAJoinedStartBeforeTheResultIsReady(t *testing.T) {
	attempt := startAttempt{done: make(chan struct{})}
	closing := make(chan struct{})
	close(closing)
	if _, err := attempt.wait(closing); err != errShuttingDown {
		t.Errorf("joined start during shutdown = %v, want %v", err, errShuttingDown)
	}
}

// A caller that joined a start can wake up after both the launch and a
// subsequent shutdown. Every caller must see the result already published.
func TestJoinedStartsKeepTheirResultAcrossShutdown(t *testing.T) {
	started := status{Name: "database", State: stateRunning, PID: 42}
	attempt := startAttempt{done: make(chan struct{}), result: started}
	closing := make(chan struct{})
	close(attempt.done)
	close(closing)
	for range 64 {
		if got, err := attempt.wait(closing); err != nil || got != started {
			t.Fatalf("joined start = %+v, %v, want %+v", got, err, started)
		}
	}
}

// Simulate a bug while retiring a stale group. Our own PID proves that
// the old leader's number has been reused, so the helper will release it.
func TestGroupCheckPanicReleasesThePendingStart(t *testing.T) {
	s := oneService(t, declaration{Name: "database"})
	service := s.declared[0]
	s.draining.remember(service, numericGroup(os.Getpid(), unix.ENOSYS))
	close(service.previous.empty) // releasing this record will panic
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("expected a panic releasing the old group")
			}
		}()
		s.start("database")
	}()
	if service.pendingStart != nil || service.status.State != stateFailed {
		t.Fatalf("after panic: pending = %v, status = %+v", service.pendingStart, service.status)
	}
}

// An endpoint session recovers a panic and drops the connection. Other
// callers must still get an answer and a later start must be able to retry.
func TestProgramCheckPanicReleasesThePendingStart(t *testing.T) {
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		s := oneService(t, declaration{Name: "database", User: account.Username})
		blocked, release := make(chan struct{}), make(chan struct{})
		s.check = func(declaration) error {
			close(blocked)
			<-release
			panic("made-up bug")
		}
		caught := make(chan any, 1)
		go func() {
			defer func() { caught <- recover() }()
			s.start("database")
		}()
		<-blocked
		joined := make(chan answer, 1)
		go func() { joined <- s.answerRequest("service start database") }()
		stop := make(chan answer, 1)
		go func() { stop <- s.answerRequest("service stop database") }()
		synctest.Wait()
		if len(stop) != 0 {
			t.Error("stop answered before the program check returned")
		}
		close(release)
		if got := <-caught; got != "made-up bug" {
			t.Fatalf("panic = %v", got)
		}
		synctest.Wait()
		select {
		case got := <-joined:
			if got.exitStatus != requestFailed || !strings.Contains(got.stderr, "internal error") {
				t.Fatalf("joined start = %+v", got)
			}
		default:
			t.Fatal("joined start still waiting after panic")
		}
		want := answer{stdout: `{"name":"database","state":"failed","error":"internal error starting the service"}` + "\n"}
		select {
		case got := <-stop:
			if got != want {
				t.Errorf("stop after panic = %+v, want %+v", got, want)
			}
		default:
			t.Fatal("stop still waiting after panic")
		}
		if got := s.list()[0]; got.State != stateFailed || !strings.Contains(got.Error, "internal error") {
			t.Fatalf("state after panic = %+v", got)
		}
		s.check = func(declaration) error { return os.ErrNotExist }
		if got := s.answerRequest("service start database"); !strings.Contains(got.stderr, os.ErrNotExist.Error()) {
			t.Fatalf("retry = %+v", got)
		}
	})
}

// Hold mu across publication, collection and replacement to give the stop
// exactly the view it would have if those three operations won the lock.
func TestWaitingStopLeavesSuccessorAlone(t *testing.T) {
	for _, outcome := range []state{stateExited, stateFailed} {
		t.Run(string(outcome), func(t *testing.T) {
			// Reserve a real child PID in case a regression sends a signal.
			child := exec.Command(os.Args[0], "-test.run=^$")
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			defer child.Wait()
			synctest.Test(t, func(t *testing.T) {
				s := oneService(t, declaration{Name: "database"})
				service := s.declared[0]
				attempt := &startAttempt{checking: true, done: make(chan struct{})}
				service.pendingStart = attempt
				reply := make(chan status, 1)
				go func() {
					got, err := s.stop(service.Name)
					if err != nil {
						t.Errorf("stop: %v", err)
					}
					reply <- got
				}()
				synctest.Wait()

				s.mu.Lock()
				// Even a reused PID must not make these the same run.
				process := started{pid: child.Process.Pid}
				running := status{Name: service.Name, State: stateRunning, PID: process.pid}
				want := status{Name: service.Name, State: outcome}
				var first *run
				if outcome == stateExited {
					service.recordLaunch(attempt, process)
					first = service.run
					attempt.result = service.status
					service.finishStart(attempt)
					want.ExitCode = new(7)
					first.final = want
					close(first.ended)
				} else {
					attempt.result, attempt.err = s.failedStartLocked(service, os.ErrNotExist)
					want = attempt.result
					service.finishStart(attempt)
				}
				next := &run{started: process, ended: make(chan struct{})}
				service.run, service.status = next, running
				s.mu.Unlock()
				synctest.Wait()
				if first != nil && first.stopRequested {
					first.kill.Stop()
					t.Error("stop tried to signal a collected run")
				}
				if next.stopRequested {
					next.kill.Stop()
					t.Error("stop targeted the successor")
				}
				close(next.ended)
				if got := <-reply; got != want {
					actual, _ := json.Marshal(got)
					expected, _ := json.Marshal(want)
					t.Errorf("stop returned %s, want the awaited attempt's %s", actual, expected)
				}
			})
		})
	}
}

// A group descriptor is needed only until the last member is collected,
// whether that is the leader itself or a child that outlives it.
func TestGroupHandleLifetime(t *testing.T) {
	RequireGroupProbe(t)
	t.Run("missing group before collection", func(t *testing.T) {
		leader := groupChild(t, 0)
		groupChild(t, leader.Process.Pid)
		group := openGroup(leader.Process.Pid)
		defer group.close()
		fd := group.pidfd
		if fd < 0 {
			t.Fatal("no group descriptor")
		}
		// The leader still holds the number. A probe that cannot see
		// this group cannot be trusted to detect its end later.
		group.checkSupport(unix.ESRCH)
		if group.pidfd >= 0 {
			t.Fatal("kept a descriptor that missed the unreaped leader")
		}
		checkClosed(t, fd)
		if err := leader.Wait(); err != nil {
			t.Fatal(err)
		}
		if group.refreshAndCheckGone() {
			t.Fatal("numeric check missed the remaining member")
		}
	})
	t.Run("log each fallback once across services", func(t *testing.T) {
		var log strings.Builder
		declarations := []declaration{{Name: "database"}, {Name: "cache"}}
		s := newServices(declarations, [2]*os.File{os.Stdout, os.Stderr}, testServiceConfig(time.Minute, &log))
		for _, owner := range s.declared {
			for range 2 {
				leader := groupChild(t, 0)
				id := leader.Process.Pid
				group := openGroup(id)
				fd := group.pidfd
				if fd < 0 {
					t.Fatal("no group descriptor")
				}
				if err := leader.Wait(); err != nil {
					t.Fatal(err)
				}
				// A temporary denial must not hide a later loss of support.
				group.useNumbers(probeFailed, unix.EPERM)
				s.logGroupFallback(owner, group)
				if !group.applyProbeResult(unix.EINVAL) || group.pidfd >= 0 {
					t.Fatal("failed probe did not fall back to the empty group's number")
				}
				s.leaderCollected(owner, group)
				checkClosed(t, fd)
			}
		}
		for _, warning := range []string{"pidfd probe failed: operation not permitted", "pidfd check unavailable: invalid argument"} {
			if strings.Count(log.String(), warning) != 1 || !strings.Contains(log.String(), `service "database": using numeric checks for process group `) {
				t.Errorf("want one %q naming the first service, got %q", warning, log.String())
			}
		}
	})
	for _, last := range []string{"leader", "member"} {
		t.Run(last, func(t *testing.T) {
			leader := groupChild(t, 0)
			id := leader.Process.Pid
			var member *exec.Cmd
			if last == "member" {
				member = groupChild(t, id)
			}
			s := oneService(t, declaration{Name: "database"})
			var log strings.Builder
			s.log = testServiceConfig(time.Minute, &log).log
			group := openGroup(id)
			fd := group.pidfd
			if fd < 0 {
				t.Fatal("no group descriptor")
			}
			retryable := []error{unix.EPERM, unix.EACCES, unix.ENOMEM, unix.EINTR}
			for _, probeErr := range retryable {
				group.checkSupport(probeErr)
				if group.pidfd != fd {
					t.Fatalf("lost pidfd after initial probe error: %v", probeErr)
				}
			}
			if err := leader.Wait(); err != nil {
				t.Fatal(err)
			}
			owner := s.declared[0]
			s.leaderCollected(owner, group)
			if member != nil {
				if owner.previous == nil || owner.previous.probe() != nil {
					t.Fatal("lost the original group while a member remained")
				}
				// A temporary error can affect any one probe.
				// The handle must still be usable on the next check.
				for _, probeErr := range retryable {
					if owner.previous.applyProbeResult(probeErr) {
						t.Fatalf("failed probe treated group as empty after %v", probeErr)
					}
					s.logGroupFallback(owner, group)
					cause := fmt.Sprintf("pidfd probe failed: %v (numeric check only)", probeErr)
					if !strings.HasSuffix(owner.previous.timeoutError(time.Second).Error(), cause) {
						t.Fatalf("failed probe did not use the numeric check after %v", probeErr)
					}
					if owner.previous.refreshAndCheckGone() {
						t.Fatalf("group %d reported empty after %v despite remaining member", id, probeErr)
					}
					if got := owner.previous.pidfd; got != fd {
						t.Fatalf("pidfd after %v = %d, want %d", probeErr, got, fd)
					}
					if got := owner.previous.timeoutError(time.Second); strings.Contains(got.Error(), "numeric check only") {
						t.Fatalf("stale numeric fallback after successful probe following %v: %v", probeErr, got)
					}
				}
				for _, probeErr := range retryable {
					want := fmt.Sprintf(`service "database": using numeric checks for process group %d: pidfd probe failed: %v`, id, probeErr)
					if strings.Count(log.String(), want) != 1 {
						t.Errorf("want one %q in log, got %q", want, log.String())
					}
				}
				if err := member.Wait(); err != nil {
					t.Fatal(err)
				}
				s.memberCollected(id)
			}
			if len(s.draining) != 0 || owner.previous != nil {
				t.Error("empty group still tracked")
			}
			checkClosed(t, fd)
		})
	}
}

func checkClosed(t *testing.T, fd int) {
	t.Helper()
	if _, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); !errors.Is(err, unix.EBADF) {
		t.Errorf("descriptor %d after close: %v, want EBADF", fd, err)
	}
}
