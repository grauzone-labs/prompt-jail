//go:build linux && !android && (amd64 || arm64)

package helper_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// The first process of a Linux system has two duties that no other process
// has. It becomes the parent of every process whose own parent has ended,
// and must clean those up when they end. And the signals that stop or
// reconfigure the system go to it alone, so it must act on them for
// everything that runs below it.
//
// Tests that use everyPlace run the helper both beside other processes
// and as process 1 of its own namespace, as in an agent container. When
// the system forbids creating a process namespace, the process-1 runs
// skip unless PROMPT_JAIL_TEST_REQUIRE_PROCESS_1 is set. See requireProcess1
// in main_test.go.

func TestProcessWhoseParentHasEndedIsCleanedUpWhenItEnds(t *testing.T) {
	for _, where := range everyPlace {
		t.Run(where.String(), func(t *testing.T) {
			dir := t.TempDir()
			h := startHelperIn(t, where, []declaredService{service(t, "careless", "abandon-outsider", dir)})
			t.Cleanup(func() { note(dir, "release", "") })
			h.waitForState(t, "careless", "exited")
			orphan := processOf(t, "outsider", dir)
			eventually(t, "the helper is the parent of the process that the service left behind", func() bool {
				return parentOf(orphan) == h.pid()
			})

			note(dir, "release", "")

			eventually(t, fmt.Sprintf("process %d is cleaned up", orphan), func() bool {
				return !processExists(orphan)
			})
		})
	}
}

func TestSignalIsPassedOnToEveryRunningService(t *testing.T) {
	for _, tc := range []struct {
		name   string
		signal syscall.Signal
		// want is what the fake service notes for the signal: the words Go
		// has for it.
		want string
	}{
		{"SIGHUP", syscall.SIGHUP, "hangup"},
		{"SIGQUIT", syscall.SIGQUIT, "quit"},
		{"SIGUSR1", syscall.SIGUSR1, "user defined signal 1"},
		{"SIGUSR2", syscall.SIGUSR2, "user defined signal 2"},
	} {
		for _, where := range everyPlace {
			t.Run(tc.name+" "+where.String(), func(t *testing.T) {
				database, web := t.TempDir(), t.TempDir()
				h := startHelperIn(t, where, []declaredService{
					service(t, "database", "serve", database),
					service(t, "web-interface", "serve", web),
				})
				readNote(t, database, "ready")
				readNote(t, web, "ready")

				h.signal(tc.signal)

				waitForNote(t, database, "signals", tc.want)
				waitForNote(t, web, "signals", tc.want)
				for _, status := range h.list(t) {
					if status.State != "running" {
						t.Errorf("service %q = %+v after the signal, want it running", status.Name, status)
					}
				}
			})
		}
	}
}

func TestStopSignalStopsEveryServiceAndEndsTheHelper(t *testing.T) {
	for _, tc := range []struct {
		name   string
		signal syscall.Signal
	}{{"SIGTERM", syscall.SIGTERM}, {"SIGINT", syscall.SIGINT}, {"SIGPWR", syscall.SIGPWR}} {
		for _, where := range everyPlace {
			t.Run(tc.name+" "+where.String(), func(t *testing.T) {
				database, web := t.TempDir(), t.TempDir()
				h := startHelperIn(t, where, []declaredService{
					service(t, "database", "serve", database),
					service(t, "web-interface", "serve", web),
				})
				readNote(t, database, "ready")
				readNote(t, web, "ready")
				services := []int{processOf(t, "serve", database), processOf(t, "serve", web)}

				h.signal(tc.signal)

				if code := h.waitForEnd(t); code != 0 {
					t.Errorf("the helper ended with exit code %d, want 0", code)
				}
				waitForNote(t, database, "signals", "terminated")
				waitForNote(t, web, "signals", "terminated")
				for _, pid := range services {
					if processExists(pid) {
						t.Errorf("process %d of a service outlived the helper", pid)
					}
				}
			})
		}
	}
}

func TestHelperThatIsToldToEndKillsAServiceThatIgnoresSIGTERM(t *testing.T) {
	for _, where := range everyPlace {
		t.Run(where.String(), func(t *testing.T) {
			dir := t.TempDir()
			h := startHelperIn(t, where, []declaredService{service(t, "database", "stubborn", dir)}, "--stop-timeout", "200ms")
			readNote(t, dir, "ready")
			pid := processOf(t, "stubborn", dir)

			h.signal(syscall.SIGTERM)

			if code := h.waitForEnd(t); code != 0 {
				t.Errorf("the helper ended with exit code %d, want 0", code)
			}
			if processExists(pid) {
				t.Errorf("process %d of the service outlived the helper", pid)
			}
		})
	}
}

func TestNoServiceStartsWhileTheHelperShutsDown(t *testing.T) {
	stubborn := t.TempDir()
	h := startHelper(t, []declaredService{
		service(t, "database", "stubborn", stubborn),
		service(t, "migration", "exit", "0"),
	}, "--stop-timeout", "2s")
	readNote(t, stubborn, "ready")
	h.waitForState(t, "migration", "exited")

	h.signal(syscall.SIGTERM)
	h.waitForLine(t, "prompt-jail-helper: stopping the services")
	got := h.request(t, "service start migration")

	want := answer{
		stderr:     `prompt-jail-helper: service "migration" could not be started: the helper is shutting down` + "\n",
		exitStatus: 4,
	}
	if got != want {
		t.Errorf("service start during the shutdown = %v, want %v", got, want)
	}
}

// A descendant outside its service's process group holds both pipes open.
// The shared output-drain deadline lets the helper exit as process 1 so
// Linux can end that descendant with the namespace.
func TestHelperEndsWithBothServiceOutputPipesOpen(t *testing.T) {
	dir := t.TempDir()
	h := startHelperIn(t, asProcess1, []declaredService{service(t, "careless", "abandon-outsider", dir)})
	t.Cleanup(func() { note(dir, "release", "") })
	h.waitForState(t, "careless", "exited")
	processOf(t, "outsider", dir)

	h.signal(syscall.SIGTERM)
	if got := h.waitForEnd(t); got != 0 {
		t.Errorf("helper exit code = %d, want 0", got)
	}
}

// The helper writes what happens to its stderr. When nobody reads that any
// more, the helper must go on: it is the process that keeps the agent
// container alive.
func TestHelperGoesOnWhenNobodyReadsItsOutput(t *testing.T) {
	dir := t.TempDir()
	h := startHelper(t, []declaredService{service(t, "database", "serve", dir)})
	readNote(t, dir, "ready")

	h.stopReading()
	// Each of these makes the helper write a line.
	h.change(t, "stop", "database")
	h.change(t, "start", "database")

	if status := h.status(t, "database"); status.State != "running" {
		t.Errorf("database = %+v, want it running", status)
	}
}

// processOf returns the ID of the fake service that runs with the
// behaviour and dir, as the system counts it. It waits until there is one.
func processOf(t *testing.T, behaviour, dir string) int {
	t.Helper()
	want := "\x00" + strings.Join([]string{runAsService, behaviour, dir}, "\x00") + "\x00"
	var found int
	eventually(t, fmt.Sprintf("a process runs as fake service %q in %s", behaviour, dir), func() bool {
		entries, err := os.ReadDir("/proc")
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			pid, err := strconv.Atoi(entry.Name())
			if err != nil {
				continue
			}
			commandLine, _ := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
			if strings.HasSuffix(string(commandLine), want) {
				found = pid
				return true
			}
		}
		return false
	})
	return found
}

// parentOf returns the ID of the parent of a process, or 0.
func parentOf(pid int) int {
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(status), "\n") {
		if value, ok := strings.CutPrefix(line, "PPid:"); ok {
			parent, _ := strconv.Atoi(strings.TrimSpace(value))
			return parent
		}
	}
	return 0
}
