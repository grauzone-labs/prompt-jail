//go:build linux && !android && (amd64 || arm64)

package helper_test

import (
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/grauzone-labs/prompt-jail/internal/helper"
)

// In these tests the helper handles requests directly so the test can
// choose when to collect a child, even while a request is waiting.
func request(s *helper.ServiceHarness, line string) <-chan answer {
	result := make(chan answer, 1)
	go func() {
		var got answer
		got.stdout, got.stderr, got.exitStatus = s.Request(line)
		result <- got
	}()
	return result
}

// assertPending lets every runnable goroutine finish its work. A request
// writes its answer to a buffered channel, so an early answer stays there.
func assertPending(t *testing.T, result <-chan answer, when string) {
	t.Helper()
	synctest.Wait()
	if len(result) != 0 {
		t.Errorf("request answered %s", when)
	}
}

// startDatabase returns the service's PID. The service leads its own
// process group, so this is also the process group ID.
func startDatabase(t *testing.T, s *helper.ServiceHarness) int {
	t.Helper()
	got := <-request(s, "service start database")
	if got.exitStatus != 0 {
		t.Fatal(got)
	}
	var started serviceStatus
	decode(t, got.stdout, &started)
	if started.State != "running" || started.PID <= 1 {
		t.Fatalf("start = %+v", started)
	}
	return started.PID
}

func TestSlowProgramCheckDoesNotDelayListStopOrReaping(t *testing.T) {
	inBothPlaces(t, func(t *testing.T) {
		dir := t.TempDir()
		file := servicesFile(t, dir, service(t, "database", "stubborn-family", dir), service(t, "slow", "exit", "0"))
		pause := helper.NewProgramCheckPause("slow")
		s := helper.NewServiceHarness(t, file, 100*time.Millisecond, pause)
		s.WatchChildren()
		startDatabase(t, s)
		readNote(t, dir, "ready")
		worker := processOf(t, "worker", dir)
		start := request(s, "service start slow")
		<-pause.Blocked
		if list := <-request(s, "service list"); !strings.Contains(list.stdout, `"state":"running"`) {
			t.Fatal(list)
		}
		if got := <-request(s, "service stop database"); got.stdout != `{"name":"database","state":"stopped","signal":9}`+"\n" {
			t.Fatal(got)
		}
		eventually(t, "the helper collects the service's orphaned worker during the slow check", func() bool {
			return !processExists(worker)
		})
		s.ShutDown()
		close(pause.Release)
		got := <-start
		list := <-request(s, "service list")
		if got.exitStatus != 4 || !strings.Contains(list.stdout, `{"name":"slow","state":"stopped"}`) {
			t.Errorf("start after shutdown = %+v, list = %+v", got, list)
		}
	})
}

// Hold back reaping instead of racing a stop timer. Even a process that
// exits at once is still stopping until the helper collects its result.
func TestStopAndStartAtTheSameTimeAreEachAnsweredWithTheirOwnResult(t *testing.T) {
	inBothPlaces(t, func(t *testing.T) {
		file := servicesFile(t, t.TempDir(), service(t, "database", "exit", "0"))
		synctest.Test(t, func(t *testing.T) {
			s := helper.NewServiceHarness(t, file, time.Minute, nil)
			before := startDatabase(t, s)
			stop := request(s, "service stop database")
			synctest.Wait()
			start := request(s, "service start database")
			assertPending(t, start, "before the stopping run was collected")

			s.ReapChild(t)
			if got := <-stop; got.exitStatus != 0 || !strings.Contains(got.stdout, `"state":"stopped"`) {
				t.Errorf("stop = %+v, want the old run stopped", got)
			}
			got := <-start
			var after serviceStatus
			decode(t, got.stdout, &after)
			if got.exitStatus != 0 || after.State != "running" || after.PID <= 1 || after.PID == before {
				t.Fatalf("start = %+v, want a new process", got)
			}
			s.ReapChild(t)
		})
	})
}

// Collect the leader and its adopted child separately. The child remains
// in the process group until the second wait, even if SIGKILL has ended it.
func TestStartWaitsForPreviousProcessGroup(t *testing.T) {
	inBothPlaces(t, func(t *testing.T) {
		dir := t.TempDir()
		note(dir, "leave", "")
		file := servicesFile(t, dir, service(t, "database", "abandon", dir))
		const timeout = 5 * time.Second
		type waitingStart struct {
			services *helper.ServiceHarness
			result   <-chan answer
			group    int
		}
		const ended = `{"name":"database","state":"exited","exitCode":0}`
		withGroup := func(t *testing.T, check func(*testing.T, waitingStart)) {
			synctest.Test(t, func(t *testing.T) {
				s := helper.NewServiceHarness(t, file, timeout, nil)
				group := startDatabase(t, s)
				s.ReapChild(t)
				if err := syscall.Kill(-group, 0); err != nil {
					t.Fatalf("expected a member of the previous group: %v", err)
				}
				start := request(s, "service start database")
				assertPending(t, start, "with the old group still present")
				if got := <-request(s, "service list"); got.stdout != `{"services":[`+ended+"]}\n" {
					t.Errorf("list = %+v", got)
				}
				check(t, waitingStart{s, start, group})
			})
		}
		checkRestart := func(t *testing.T, s *helper.ServiceHarness, start <-chan answer, then time.Time) {
			t.Helper()
			if got := <-start; got.exitStatus != 0 || !strings.Contains(got.stdout, `"state":"running"`) || !time.Now().Equal(then) {
				t.Fatalf("start after group emptied = %+v after %v", got, time.Since(then))
			}
			s.ReapChild(t)
			s.ReapChild(t)
		}
		t.Run("empty", func(t *testing.T) {
			withGroup(t, func(t *testing.T, start waitingStart) {
				then := time.Now()
				start.services.ReapChild(t)
				checkRestart(t, start.services, start.result, then)
			})
		})
		t.Run("empty at deadline", func(t *testing.T) {
			withGroup(t, func(t *testing.T, start waitingStart) {
				// Collect the last member outside the helper, as another
				// parent could. No notification will wake the start.
				collectGroupMember(t, start.group)
				checkRestart(t, start.services, start.result, time.Now().Add(timeout))
			})
		})
		t.Run("stop", func(t *testing.T) {
			withGroup(t, func(t *testing.T, start waitingStart) {
				s := start.services
				joined := request(s, "service start database")
				assertPending(t, joined, "before the stop")
				then := time.Now()
				stop := <-request(s, "service stop database")
				synctest.Wait()
				if len(start.result) == 0 || len(joined) == 0 || !time.Now().Equal(then) {
					t.Error("stop did not release both starts while the group was still present")
				}
				s.ReapChild(t)
				checkCancelledRestart(t, s, stop, `{"name":"database","state":"stopped","exitCode":0}`, start.result, joined)
				checkRestart(t, s, request(s, "service start database"), time.Now())
			})
		})
		t.Run("timeout", func(t *testing.T) {
			hasPIDFD := helper.GroupProbeAvailable(t)
			withGroup(t, func(t *testing.T, start waitingStart) {
				const fallback = "using numeric checks for process group "
				if !hasPIDFD && !strings.Contains(start.services.Log.String(), fallback) {
					t.Error("numeric fallback was not logged before timeout")
				}
				then := time.Now()
				got := <-start.result
				cause := fmt.Sprintf("processes of the previous run remain in process group %d after waiting 5s", start.group)
				if !hasPIDFD {
					prefix := fmt.Sprintf("%s%d: ", fallback, start.group)
					_, message, found := strings.Cut(start.services.Log.String(), prefix)
					reason, _, _ := strings.Cut(message, "\n")
					if !found || reason == "" {
						t.Fatal("missing numeric fallback reason")
					}
					cause = fmt.Sprintf("could not confirm that process group %d was empty after waiting 5s: %s (numeric check only)", start.group, reason)
				}
				if time.Since(then) != timeout || got.exitStatus != 1 || !strings.Contains(got.stderr, cause) || !strings.Contains(start.services.Log.String(), cause) {
					t.Errorf("start after %v = %+v, log %q", time.Since(then), got, start.services.Log.String())
				}
				if failed := <-request(start.services, "service list"); !strings.Contains(failed.stdout, `"state":"failed"`) || !strings.Contains(failed.stdout, cause) {
					t.Errorf("after timeout: %+v", failed)
				}
				retry := request(start.services, "service start database")
				assertPending(t, retry, "while retrying with the old group still present")
				stop := <-request(start.services, "service stop database")
				checkCancelledRestart(t, start.services, stop, `{"name":"database","state":"stopped"}`, retry)
				retry = request(start.services, "service start database")
				assertPending(t, retry, "after cancelling the earlier retry")
				start.services.ReapChild(t)
				checkRestart(t, start.services, retry, time.Now())
				want := 0
				if !hasPIDFD {
					want = 1
				}
				if got := strings.Count(start.services.Log.String(), fallback); got != want {
					t.Errorf("numeric fallback logged %d times, want %d", got, want)
				}
			})
		})
		t.Run("shutdown", func(t *testing.T) {
			withGroup(t, func(t *testing.T, start waitingStart) {
				start.services.ShutDown()
				if got := <-start.result; got.exitStatus != 4 {
					t.Errorf("start during shutdown: %+v", got)
				}
				if got := <-request(start.services, "service list"); got.stdout != `{"services":[`+ended+"]}\n" {
					t.Errorf("list after interrupted start = %+v", got)
				}
				start.services.ReapChild(t)
			})
		})
	})
}

// Hold back collection until the first stop is pending. A second stop
// must cancel a restart even when the previous state is already stopped.
func TestStopCancelsRestartOfStoppedService(t *testing.T) {
	inBothPlaces(t, func(t *testing.T) {
		dir := t.TempDir()
		note(dir, "leave", "")
		file := servicesFile(t, dir, service(t, "database", "abandon", dir))
		synctest.Test(t, func(t *testing.T) {
			s := helper.NewServiceHarness(t, file, time.Minute, nil)
			startDatabase(t, s)
			s.WaitForChild(t)
			first := request(s, "service stop database")
			assertPending(t, first, "before collecting the leader")
			s.ReapChild(t)
			stopped := <-first
			start := request(s, "service start database")
			assertPending(t, start, "before collecting the last group member")
			stop := <-request(s, "service stop database")
			s.ReapChild(t)
			if stop != stopped {
				t.Errorf("first stop = %+v, second stop = %+v", stopped, stop)
			}
			checkCancelledRestart(t, s, stop, `{"name":"database","state":"stopped","exitCode":0}`, start)
		})
	})
}

func checkCancelledRestart(t *testing.T, s *helper.ServiceHarness, stop answer, state string, starts ...<-chan answer) {
	t.Helper()
	want := answer{exitStatus: 1, stderr: "prompt-jail-helper: service \"database\" could not be started: cancelled by service stop\n"}
	for _, start := range starts {
		if got := <-start; got != want {
			t.Errorf("cancelled start = %+v, want %+v", got, want)
		}
	}
	list := <-request(s, "service list")
	if strings.Count(s.Log.String(), strings.TrimPrefix(want.stderr, "prompt-jail-helper: ")) != 1 {
		t.Errorf("want one cancellation in the log, got %q", s.Log.String())
	}
	if stop != (answer{stdout: state + "\n"}) || list != (answer{stdout: `{"services":[` + state + "]}\n"}) ||
		strings.Count(s.Log.String(), `starting service "database"`) != 1 {
		t.Fatalf("stop = %+v, list = %+v, log = %q", stop, list, s.Log.String())
	}
}

// Delay the stop until the first run has exited, the helper has collected
// it and a second run has started. Only the stop's wakeup is simulated.
func TestWaitingStopAfterRealRestart(t *testing.T) {
	inBothPlaces(t, func(t *testing.T) {
		file := servicesFile(t, t.TempDir(), service(t, "database", "exit", "7"))
		synctest.Test(t, func(t *testing.T) {
			pause := helper.NewProgramCheckPause("database")
			s := helper.NewServiceHarness(t, file, time.Minute, pause)
			start := request(s, "service start database")
			<-pause.Blocked
			stop := request(s, "service stop database")
			assertPending(t, stop, "during the first program check")
			resume := s.HoldWaitingStop(t, "database")
			pause.ReleaseForRestart()
			if got := <-start; got.exitStatus != 0 {
				t.Fatal(got)
			}
			s.ReapChild(t)
			next := startDatabase(t, s)
			resume()
			synctest.Wait()
			// Collect even on a regression so a misdirected stop can finish.
			s.ReapChild(t)
			if strings.Contains(s.Log.String(), `stopping service "database"`) {
				t.Errorf("stop targeted the successor (PID %d): %s", next, s.Log.String())
			}
			want := answer{stdout: `{"name":"database","state":"exited","exitCode":7}` + "\n"}
			if got := <-stop; got != want {
				t.Errorf("waiting stop = %+v, want the first run's result %+v", got, want)
			}
		})
	})
}

// Once a start is checking the program, a stop for that service must
// stop the resulting run. Other requests can still observe the old state.
func TestStopDuringProgramCheckStopsTheNewRun(t *testing.T) {
	inBothPlaces(t, func(t *testing.T) {
		file := servicesFile(t, t.TempDir(), service(t, "database", "exit", "0"))
		for _, outcome := range []string{"launch", "shutdown"} {
			t.Run(outcome, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					pause := helper.NewProgramCheckPause("database")
					s := helper.NewServiceHarness(t, file, time.Minute, pause)
					start := request(s, "service start database")
					<-pause.Blocked
					stop := request(s, "service stop database")
					assertPending(t, stop, "before the program check finished")
					if got := <-request(s, "service list"); !strings.Contains(got.stdout, `"state":"stopped"`) {
						t.Fatal(got)
					}
					if outcome == "shutdown" {
						joined := request(s, "service start database")
						assertPending(t, joined, "before shutdown interrupted the shared start")
						s.ShutDown()
						if got := <-joined; got.exitStatus != 4 {
							t.Errorf("joined start during shutdown = %+v", got)
						}
						assertPending(t, start, "before the blocked check returned")
						want := answer{stdout: `{"name":"database","state":"stopped"}` + "\n"}
						if got := <-stop; got != want {
							t.Errorf("stop during shutdown = %+v, want the pre-check state %+v", got, want)
						}
						close(pause.Release)
						if got := <-start; got.exitStatus != 4 {
							t.Errorf("interrupted start = %+v", got)
						}
						return
					}
					close(pause.Release)
					if got := <-start; got.exitStatus != 0 {
						t.Fatal(got)
					}
					assertPending(t, stop, "before the new run was collected")
					s.ReapChild(t)
					if got := <-stop; got.exitStatus != 0 || !strings.Contains(got.stdout, `"state":"stopped"`) {
						t.Errorf("stop after program check = %+v", got)
					}
				})
			})
		}
	})
}

// Pause the first start at its program check. The second request must
// wait for the same result, including the same process ID.
func TestConcurrentStartsShareOneLaunch(t *testing.T) {
	inBothPlaces(t, func(t *testing.T) {
		file := servicesFile(t, t.TempDir(), service(t, "database", "exit", "0"))
		synctest.Test(t, func(t *testing.T) {
			pause := helper.NewProgramCheckPause("database")
			s := helper.NewServiceHarness(t, file, time.Minute, pause)
			first := request(s, "service start database")
			select {
			case <-pause.Blocked:
			case got := <-first:
				s.ReapChild(t)
				t.Fatalf("start answered before the program check was released: %+v", got)
			}
			second := request(s, "service start database")
			assertPending(t, second, "before the first program check finished")
			close(pause.Release)
			a, b := <-first, <-second
			if a.exitStatus != 0 || !strings.Contains(a.stdout, `"state":"running"`) || a != b {
				t.Fatalf("concurrent starts = %+v and %+v, want the same running service", a, b)
			}
			s.ReapChild(t)
		})
	})
}

// An adopted child may have taken an old leader's ID. Once we collect
// that child, probing the group alone cannot distinguish the two runs.
func TestCollectingAReusedLeaderReleasesOnlyTheOldGroup(t *testing.T) {
	inBothPlaces(t, func(t *testing.T) {
		dir := t.TempDir()
		file := servicesFile(t, dir, service(t, "database", "exit", "0"))
		s := helper.NewServiceHarness(t, file, time.Minute, nil)
		leader, _ := otherGroup(t, dir)
		id := leader.Process.Pid
		old := s.RememberGroup(t, "database", id)
		s.ReapChild(t)
		select {
		case <-old:
		default:
			t.Error("new group kept the old group's waiter blocked")
		}
		if err := syscall.Kill(-id, 0); err != nil {
			t.Fatalf("the other process group should still exist: %v", err)
		}
	})
}

// collectGroupMember reaps a child without notifying the helper.
func collectGroupMember(t *testing.T, group int) {
	t.Helper()
	for {
		_, err := syscall.Wait4(-group, nil, 0, nil)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		return
	}
}

// otherGroup starts a short-lived leader and a member that outlives it.
func otherGroup(t *testing.T, dir string) (*exec.Cmd, *exec.Cmd) {
	t.Helper()
	leader := exec.Command(testProgram(), runAsService, "exit", "0")
	leader.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := leader.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { leader.Process.Release() })
	id := leader.Process.Pid
	// The leader keeps its group ID until we reap it. Keep another
	// member in the new group even after the leader exits.
	member := exec.Command(testProgram(), runAsService, "outsider", dir)
	member.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: id}
	if err := member.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		member.Process.Kill()
		member.Wait()
	})

	return leader, member
}

// Both groups have lost their leader. Only the original group is empty.
// Neither the member's exit nor the replacement leader's goes through
// the helper, so it cannot infer reuse from either child's PID.
func TestRestartAfterAnotherParentCollectsTheReusedLeader(t *testing.T) {
	helper.RequireGroupProbe(t)
	inBothPlaces(t, func(t *testing.T) {
		dir := t.TempDir()
		note(dir, "leave", "")
		file := servicesFile(t, dir, service(t, "database", "abandon", dir))
		synctest.Test(t, func(t *testing.T) {
			s := helper.NewServiceHarness(t, file, time.Minute, nil)
			old := startDatabase(t, s)
			s.ReapChild(t)
			collectGroupMember(t, old)

			other, _ := otherGroup(t, dir)
			id := other.Process.Pid
			if err := other.Wait(); err != nil {
				t.Fatal(err)
			}
			s.ReuseGroupNumber(t, old, id)
			defer func() {
				if err := syscall.Kill(-id, 0); err != nil {
					t.Errorf("unrelated group should still exist: %v", err)
				}
			}()
			then := time.Now()
			got := <-request(s, "service start database")
			if got.exitStatus != 0 || !time.Now().Equal(then) {
				t.Fatalf("unrelated group delayed restart: %+v after %v", got, time.Since(then))
			}
			s.ReapChild(t)
			s.ReapChild(t)
		})
	})
}

// A numeric check alone cannot tell the two leaderless groups apart.
// It must wait until the replacement group is gone before allowing a retry.
func TestRestartWithoutGroupHandle(t *testing.T) {
	inBothPlaces(t, func(t *testing.T) {
		dir := t.TempDir()
		file := servicesFile(t, dir, service(t, "database", "exit", "0"))
		synctest.Test(t, func(t *testing.T) {
			s := helper.NewServiceHarness(t, file, time.Minute, nil)
			leader, member := otherGroup(t, dir)
			id := leader.Process.Pid
			if err := leader.Wait(); err != nil {
				t.Fatal(err)
			}
			s.RememberGroup(t, "database", id)
			then := time.Now()
			got := <-request(s, "service start database")
			want := fmt.Sprintf("could not confirm that process group %d was empty after waiting 1m0s: pidfd check unavailable: function not implemented (numeric check only)", id)
			if got.exitStatus != 1 || !strings.Contains(got.stderr, want) || time.Since(then) != time.Minute {
				t.Fatalf("restart with an ambiguous group = %+v after %v", got, time.Since(then))
			}
			if strings.Count(s.Log.String(), want) != 1 {
				t.Errorf("want one numeric fallback diagnostic in log, got %q", s.Log.String())
			}
			note(dir, "release", "")
			if err := member.Wait(); err != nil {
				t.Fatal(err)
			}
			then = time.Now()
			startDatabase(t, s)
			if !time.Now().Equal(then) {
				t.Error("retry waited for an empty group")
			}
			s.ReapChild(t)
		})
	})
}
