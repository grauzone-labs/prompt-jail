//go:build linux && !android && (amd64 || arm64)

package helper

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/unix"
)

// The external tests provide real service declarations and process
// namespaces. These test-only entry points control checks and reaping.
type ServiceForTest = declaration

func blockSecondCheck(blocked chan<- struct{}, release <-chan struct{}) func(string) error {
	checks := 0
	return func(path string) error {
		checks++
		if checks == 2 {
			close(blocked)
			<-release
		}
		return checkProgram(path)
	}
}

func RunWithSecondCheckBlocked(file, key string, checking chan<- struct{}, release <-chan struct{}, output io.Writer) error {
	parsed := options{servicesFile: file, managementListen: "127.0.0.1:0", managementKeyFile: key, stopTimeout: 3 * time.Second}
	check := blockSecondCheck(checking, release)
	var mu sync.Mutex
	log := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		fmt.Fprintf(output, format+"\n", args...)
	}
	return runHelper(parsed, [2]*sink{newSink(io.Discard), newSink(io.Discard)}, log, check)
}

func request(s *services, line string) <-chan answer {
	result := make(chan answer, 1)
	go func() { result <- s.answerRequest(line) }()
	return result
}

// Wait for an exit without collecting it. The test controls exactly when
// the helper learns of the exit by calling cleanUpOne.
func reapChild(t *testing.T, s *services) {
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
	if !s.cleanUpOne() {
		t.Fatal("the helper did not collect the child")
	}
}

func CheckSlowProgram(t *testing.T, database, slow declaration, ready func()) {
	blocked, release := make(chan struct{}), make(chan struct{})
	check := blockSecondCheck(blocked, release)
	s := newServices([]declaration{database, slow}, 100*time.Millisecond, [2]*os.File{os.Stdout, os.Stderr}, t.Logf, check)
	s.watchChildren()
	if _, err := s.start("database"); err != nil {
		t.Fatal(err)
	}
	ready()
	start := request(s, "service start slow")
	<-blocked
	if list := s.answerRequest("service list"); !strings.Contains(list.stdout, `"state":"running"`) {
		t.Fatal(list)
	}
	if got := s.answerRequest("service stop database"); got.stdout != `{"name":"database","state":"stopped","signal":9}`+"\n" {
		t.Fatal(got)
	}
	s.shutDown(syscall.SIGTERM)
	close(release)
	if got := <-start; got.exitStatus != 4 || s.list()[1].State != stateStopped {
		t.Errorf("start after shutdown = %+v, want refusal and no launch", got)
	}
}

// Hold back reaping instead of racing a stop timer. Even a process that
// exits at once is still stopping until the helper collects its result.
func CheckStopAndStart(t *testing.T, database declaration) {
	synctest.Test(t, func(t *testing.T) {
		s := newServices([]declaration{database}, time.Minute, [2]*os.File{os.Stdout, os.Stderr}, t.Logf, checkProgram)
		before, err := s.start("database")
		if err != nil {
			t.Fatal(err)
		}
		stop := request(s, "service stop database")
		synctest.Wait()
		start := request(s, "service start database")
		synctest.Wait()
		select {
		case got := <-start:
			t.Fatalf("start answered before the stopping run was collected: %+v", got)
		default:
		}

		reapChild(t, s)
		if got := <-stop; got.exitStatus != 0 || !strings.Contains(got.stdout, `"state":"stopped"`) {
			t.Errorf("stop = %+v, want the old run stopped", got)
		}
		got := <-start
		if after := s.list()[0]; got.exitStatus != 0 || !strings.Contains(got.stdout, `"state":"running"`) || after.PID == before.PID {
			t.Fatalf("start = %+v, want a new process", got)
		}
		reapChild(t, s)
	})
}

// Collect the leader and its adopted child separately. The child remains
// in the process group until the second wait, even if SIGKILL has already
// ended it. Run in a child so adopting orphans cannot affect other tests.
func CheckPreviousGroup(t *testing.T, database declaration) {
	if err := adoptOrphans(); err != nil {
		t.Fatal(err)
	}
	const timeout = 5 * time.Second
	withGroup := func(t *testing.T, check func(*testing.T, *services, <-chan answer, *strings.Builder)) {
		synctest.Test(t, func(t *testing.T) {
			var log strings.Builder
			record := func(format string, args ...any) { fmt.Fprintf(&log, format+"\n", args...) }
			s := newServices([]declaration{database}, timeout, [2]*os.File{os.Stdout, os.Stderr}, record, checkProgram)
			before, err := s.start("database")
			if err != nil {
				t.Fatal(err)
			}
			reapChild(t, s)
			if err := syscall.Kill(-before.PID, 0); err != nil {
				t.Fatalf("expected a member of the previous group: %v", err)
			}
			start := request(s, "service start database")
			synctest.Wait()
			select {
			case got := <-start:
				t.Fatalf("start answered with the old group still present: %+v", got)
			default:
			}
			const ended = `{"name":"database","state":"exited","exitCode":0}`
			if got := s.answerRequest("service stop database"); got.stdout != ended+"\n" {
				t.Errorf("stop = %+v", got)
			}
			if got := s.answerRequest("service list"); got.stdout != `{"services":[`+ended+"]}\n" {
				t.Errorf("list = %+v", got)
			}
			check(t, s, start, &log)
		})
	}
	checkRestart := func(t *testing.T, s *services, start <-chan answer, then time.Time) {
		t.Helper()
		if got := <-start; got.exitStatus != 0 || !strings.Contains(got.stdout, `"state":"running"`) || !time.Now().Equal(then) {
			t.Fatalf("start after group emptied = %+v after %v", got, time.Since(then))
		}
		reapChild(t, s)
		reapChild(t, s)
	}
	t.Run("empty", func(t *testing.T) {
		withGroup(t, func(t *testing.T, s *services, start <-chan answer, _ *strings.Builder) {
			then := time.Now()
			reapChild(t, s)
			checkRestart(t, s, start, then)
		})
	})
	t.Run("timeout", func(t *testing.T) {
		withGroup(t, func(t *testing.T, s *services, start <-chan answer, log *strings.Builder) {
			then := time.Now()
			got := <-start
			const cause = "processes of the previous run are still running"
			if time.Since(then) != timeout || got.exitStatus != 1 || !strings.Contains(got.stderr, cause) || !strings.Contains(log.String(), cause) {
				t.Fatalf("start after %v = %+v, log %q", time.Since(then), got, log.String())
			}
			if failed := s.list()[0]; failed.State != stateFailed || !strings.Contains(failed.Error, cause) {
				t.Fatalf("after timeout: %+v", failed)
			}
			reapChild(t, s)
			checkRestart(t, s, request(s, "service start database"), time.Now())
		})
	})
	t.Run("shutdown", func(t *testing.T) {
		withGroup(t, func(t *testing.T, s *services, start <-chan answer, _ *strings.Builder) {
			s.shutDown(syscall.SIGTERM)
			if got := <-start; got.exitStatus != 4 {
				t.Fatalf("start during shutdown: %+v", got)
			}
			reapChild(t, s)
		})
	})
}

func TestRepeatedShutdownKeepsStartsClosed(t *testing.T) {
	s := newServices([]declaration{{Name: "database"}}, time.Minute, [2]*os.File{}, t.Logf, checkProgram)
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
		s := newServices([]declaration{database}, time.Minute, [2]*os.File{}, t.Logf, checkProgram)
		old := &processGroup{id: other.Process.Pid, empty: make(chan struct{})}
		s.declared[0].previous = old
		s.draining[old.id] = s.declared[0]
		then := time.Now()
		if got := s.answerRequest("service start database"); !strings.Contains(got.stderr, missing) || !time.Now().Equal(then) {
			t.Errorf("start should check the program without waiting for another group, got %+v after %v", got, time.Since(then))
		}
	})
}
