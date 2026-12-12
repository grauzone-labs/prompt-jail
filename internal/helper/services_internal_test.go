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
		s.mu.Lock()
		s.rememberGroupLocked(owner, other.Process.Pid)
		s.mu.Unlock()
		then := time.Now()
		if got := s.answerRequest("service start database"); !strings.Contains(got.stderr, missing) || !time.Now().Equal(then) {
			t.Errorf("start should check the program without waiting for another group, got %+v after %v", got, time.Since(then))
		}
	})
}
