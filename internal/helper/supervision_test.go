//go:build linux && !android && (amd64 || arm64)

package helper_test

import (
	"fmt"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/grauzone-labs/prompt-jail/internal/helper"
)

// In these tests the helper handles requests directly so the test can
// choose when to collect a child, even while a request is waiting.
func request(s *helper.TestServices, line string) <-chan answer {
	result := make(chan answer, 1)
	go func() {
		var got answer
		got.stdout, got.stderr, got.exitStatus = s.Request(line)
		result <- got
	}()
	return result
}

// startDatabase returns the process group ID of the new service.
func startDatabase(t *testing.T, s *helper.TestServices) int {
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
		file := servicesFile(t, dir, service(t, "database", "stubborn", dir), service(t, "slow", "exit", "0"))
		pause := helper.NewProgramCheckPause()
		s := helper.NewTestServices(t, file, 100*time.Millisecond, pause)
		s.WatchChildren()
		startDatabase(t, s)
		readNote(t, dir, "ready")
		start := request(s, "service start slow")
		<-pause.Blocked
		if list := <-request(s, "service list"); !strings.Contains(list.stdout, `"state":"running"`) {
			t.Fatal(list)
		}
		if got := <-request(s, "service stop database"); got.stdout != `{"name":"database","state":"stopped","signal":9}`+"\n" {
			t.Fatal(got)
		}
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
			s := helper.NewTestServices(t, file, time.Minute, nil)
			before := startDatabase(t, s)
			stop := request(s, "service stop database")
			synctest.Wait()
			start := request(s, "service start database")
			synctest.Wait()
			select {
			case got := <-start:
				t.Fatalf("start answered before the stopping run was collected: %+v", got)
			default:
			}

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
			services *helper.TestServices
			result   <-chan answer
			group    int
		}
		withGroup := func(t *testing.T, check func(*testing.T, waitingStart)) {
			synctest.Test(t, func(t *testing.T) {
				s := helper.NewTestServices(t, file, timeout, nil)
				group := startDatabase(t, s)
				s.ReapChild(t)
				if err := syscall.Kill(-group, 0); err != nil {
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
				if got := <-request(s, "service stop database"); got.stdout != ended+"\n" {
					t.Errorf("stop = %+v", got)
				}
				if got := <-request(s, "service list"); got.stdout != `{"services":[`+ended+"]}\n" {
					t.Errorf("list = %+v", got)
				}
				check(t, waitingStart{s, start, group})
			})
		}
		checkRestart := func(t *testing.T, s *helper.TestServices, start <-chan answer, then time.Time) {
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
		t.Run("timeout", func(t *testing.T) {
			withGroup(t, func(t *testing.T, start waitingStart) {
				then := time.Now()
				got := <-start.result
				cause := fmt.Sprintf("processes of the previous run are still running in group %d after 5s", start.group)
				if time.Since(then) != timeout || got.exitStatus != 1 || !strings.Contains(got.stderr, cause) || !strings.Contains(start.services.Log.String(), cause) {
					t.Errorf("start after %v = %+v, log %q", time.Since(then), got, start.services.Log.String())
				}
				if failed := <-request(start.services, "service list"); !strings.Contains(failed.stdout, `"state":"failed"`) || !strings.Contains(failed.stdout, cause) {
					t.Errorf("after timeout: %+v", failed)
				}
				start.services.ReapChild(t)
				checkRestart(t, start.services, request(start.services, "service start database"), time.Now())
			})
		})
		t.Run("shutdown", func(t *testing.T) {
			withGroup(t, func(t *testing.T, start waitingStart) {
				start.services.ShutDown()
				if got := <-start.result; got.exitStatus != 4 {
					t.Errorf("start during shutdown: %+v", got)
				}
				start.services.ReapChild(t)
			})
		})
	})
}
