//go:build linux && !android && (amd64 || arm64)

package helper

import (
	"os"
	"os/exec"
	"os/user"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

func oneService(t *testing.T, d declaration) *services {
	t.Helper()
	config := serviceConfig{stopTimeout: time.Minute, log: t.Logf, check: checkProgram}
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

func TestShutdownInterruptsAJoinedStartStillCheckingItsProgram(t *testing.T) {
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
