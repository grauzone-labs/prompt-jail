//go:build linux && !android && (amd64 || arm64)

package helper

import (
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

// Collect the leader and its adopted child separately. The child remains
// in the process group until the second wait, even if SIGKILL has already
// ended it. Run in a child so adopting orphans cannot affect other tests.
func TestStartWaitsForPreviousProcessGroup(t *testing.T) {
	const child = "PROMPT_JAIL_TEST_PREVIOUS_GROUP"
	if os.Getenv(child) == "" {
		program, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(program, "-test.run=^TestStartWaitsForPreviousProcessGroup$", "-test.timeout=30s")
		cmd.Env = append(os.Environ(), child+"=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("group test: %v\n%s", err, out)
		}
		return
	}
	if err := adoptOrphans(); err != nil {
		t.Fatal(err)
	}
	for _, event := range []string{"empty", "timeout", "shutdown"} {
		t.Run(event, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(dir+"/leave", nil, 0600); err != nil {
				t.Fatal(err)
			}
			synctest.Test(t, func(t *testing.T) {
				var log strings.Builder
				const timeout = 5 * time.Second
				s := newServices([]declaration{testService(t, "database", "abandon", dir)}, timeout, [2]*os.File{os.Stdout, os.Stderr}, func(format string, args ...any) { fmt.Fprintf(&log, format+"\n", args...) })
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
				switch event {
				case "timeout":
					then := time.Now()
					got := <-start
					const cause = "processes of the previous run are still running"
					if time.Since(then) != timeout || got.exitStatus != 1 || !strings.Contains(got.stderr, cause) || !strings.Contains(log.String(), cause) {
						t.Fatalf("start after %v = %+v, log %q", time.Since(then), got, log.String())
					}
					if failed := s.list()[0]; failed.State != stateFailed || !strings.Contains(failed.Error, cause) {
						t.Fatalf("after timeout: %+v", failed)
					}
				case "shutdown":
					s.shutDown(syscall.SIGTERM)
					if got := <-start; got.exitStatus != 4 {
						t.Fatalf("start during shutdown: %+v", got)
					}
					reapChild(t, s)
					return
				}
				then := time.Now()
				reapChild(t, s)
				if event == "timeout" {
					start = request(s, "service start database")
				}
				if got := <-start; got.exitStatus != 0 || !strings.Contains(got.stdout, `"state":"running"`) || !time.Now().Equal(then) {
					t.Fatalf("start after group emptied = %+v after %v", got, time.Since(then))
				}
				reapChild(t, s)
				reapChild(t, s)
			})
		})
	}
}
