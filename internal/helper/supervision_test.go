//go:build linux && !android && (amd64 || arm64)

package helper

import (
	"os"
	"os/user"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/unix"
)

func testService(t *testing.T, name string, args ...string) declaration {
	t.Helper()
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return declaration{Name: name, User: account.Username, Command: append([]string{program, "run-as-service"}, args...)}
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

func TestSlowProgramCheckDoesNotDelayListStopOrReaping(t *testing.T) {
	dir := t.TempDir()
	blocked, release := make(chan struct{}), make(chan struct{})

	s := newServices([]declaration{
		testService(t, "database", "stubborn", dir),
		testService(t, "slow", "exit", "0"),
	}, 100*time.Millisecond, [2]*os.File{os.Stdout, os.Stderr}, t.Logf)
	running, err := s.start("database")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if release != nil {
			close(release)
		}
		if running.PID != 0 {
			syscall.Kill(running.PID, syscall.SIGKILL)
			reapChild(t, s)
		}
	}()
	for deadline := time.Now().Add(5 * time.Second); ; {
		if _, err := os.Stat(dir + "/ready"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("service did not start")
		}
		time.Sleep(time.Millisecond)
	}
	s.checkProgram = func(path string) error {
		close(blocked)
		<-release
		return checkProgram(path)
	}
	start := request(s, "service start slow")
	<-blocked
	select {
	case list := <-request(s, "service list"):
		if !strings.Contains(list.stdout, `"state":"running"`) {
			t.Fatal(list)
		}
	case <-time.After(time.Second):
		t.Fatal("service list blocked on the program check")
	}
	stop := request(s, "service stop database")
	for deadline := time.Now().Add(5 * time.Second); !s.cleanUpOne(); {
		if time.Now().After(deadline) {
			t.Fatal("service did not end while the check was blocked")
		}
		time.Sleep(time.Millisecond)
	}
	running.PID = 0
	if got := <-stop; got.stdout != `{"name":"database","state":"stopped","signal":9}`+"\n" {
		t.Fatal(got)
	}

	s.shutDown(syscall.SIGTERM)
	close(release)
	if got := <-start; got.exitStatus != 4 || s.list()[1].State != stateStopped {
		t.Errorf("start after shutdown = %+v, want refusal and no launch", got)
	}
	release = nil
}

// Hold back reaping instead of racing a stop timer. Even a process that
// exits at once is still stopping until the helper collects its result.
func TestStopAndStartAtTheSameTimeAreEachAnsweredWithTheirOwnResult(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newServices([]declaration{testService(t, "database", "exit", "0")}, time.Minute, [2]*os.File{os.Stdout, os.Stderr}, t.Logf)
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
