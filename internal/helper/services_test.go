//go:build linux && !android && (amd64 || arm64)

package helper_test

import (
	"fmt"
	"os"
	"os/user"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestDeclaredServicesRunAndAreListed(t *testing.T) {
	database, web := t.TempDir(), t.TempDir()
	h := startHelper(t, []declaredService{
		service(t, "database", "serve", database),
		service(t, "web-interface", "serve", web),
	})

	listed := h.list(t)

	if len(listed) != 2 || listed[0].Name != "database" || listed[1].Name != "web-interface" {
		t.Fatalf("service list = %+v, want database and web-interface, in the order of the services file", listed)
	}
	for _, status := range listed {
		if status.State != "running" || !processExists(status.PID) {
			t.Errorf("service %q = %+v, want it running as an existing process", status.Name, status)
		}
	}
	readNote(t, database, "ready")
	readNote(t, web, "ready")
}

func TestHelperWithoutServicesListsNone(t *testing.T) {
	h := startHelper(t, nil)

	got := h.request(t, "service list")

	want := answer{stdout: `{"services":[]}` + "\n"}
	if got != want {
		t.Errorf("service list = %v, want %v", got, want)
	}
}

func TestServiceStartsAsItsUserWithAnEnvironmentOfItsOwn(t *testing.T) {
	dir := t.TempDir()
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	startHelper(t, []declaredService{service(t, "database", "serve", dir)})

	readNote(t, dir, "ready")

	if got, want := readNote(t, dir, "user"), fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()); got != want {
		t.Errorf("the service runs with user and group ID %s, want %s", got, want)
	}
	if got := readNote(t, dir, "folder"); got != "/" {
		t.Errorf("the service starts in the folder %q, want %q", got, "/")
	}
	want := strings.Join([]string{
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"HOME=" + account.HomeDir,
		"USER=" + account.Username,
		"LOGNAME=" + account.Username,
	}, "\n")
	if got := readNote(t, dir, "environment"); got != want {
		t.Errorf("the service has the environment\n%s\nwant\n%s", got, want)
	}
}

func TestStoppedServiceHasEndedAndIsCleanedUp(t *testing.T) {
	dir := t.TempDir()
	h := startHelper(t, []declaredService{service(t, "database", "serve", dir)})
	readNote(t, dir, "ready")
	pid := h.status(t, "database").PID

	stopped := h.change(t, "stop", "database")

	exitCode := 0
	if stopped.State != "stopped" || stopped.PID != 0 || stopped.ExitCode == nil || *stopped.ExitCode != exitCode {
		t.Errorf("service stop = %+v, want the service stopped, with exit code 0 and no process", stopped)
	}
	if processExists(pid) {
		t.Errorf("process %d of the stopped service still exists", pid)
	}
	if got := readNote(t, dir, "signals"); got != "terminated" {
		t.Errorf("the service received the signals %q, want SIGTERM alone", got)
	}
	if listed := h.status(t, "database"); listed.State != "stopped" {
		t.Errorf("service list = %+v, want the service stopped", listed)
	}
}

func TestStoppedServiceCanBeStartedAgain(t *testing.T) {
	dir := t.TempDir()
	h := startHelper(t, []declaredService{service(t, "database", "serve", dir)})
	readNote(t, dir, "ready")
	first := h.status(t, "database").PID
	h.change(t, "stop", "database")
	if err := os.Remove(dir + "/ready"); err != nil {
		t.Fatal(err)
	}

	started := h.change(t, "start", "database")

	if started.State != "running" || started.PID == first || !processExists(started.PID) {
		t.Errorf("service start = %+v, want the service running as a new process, not as %d", started, first)
	}
	readNote(t, dir, "ready")
}

func TestStartingARunningServiceLeavesItRunning(t *testing.T) {
	dir := t.TempDir()
	h := startHelper(t, []declaredService{service(t, "database", "serve", dir)})
	running := h.status(t, "database")

	started := h.change(t, "start", "database")

	if started.State != "running" || started.PID != running.PID {
		t.Errorf("service start = %+v, want the running service unchanged: %+v", started, running)
	}
}

func TestStoppingAServiceLeavesTheOthersRunning(t *testing.T) {
	database, web := t.TempDir(), t.TempDir()
	h := startHelper(t, []declaredService{
		service(t, "database", "serve", database),
		service(t, "web-interface", "serve", web),
	})
	readNote(t, web, "ready")

	h.change(t, "stop", "database")

	if other := h.status(t, "web-interface"); other.State != "running" || !processExists(other.PID) {
		t.Errorf("web-interface = %+v after database was stopped, want it running", other)
	}
	if exists(web + "/signals") {
		t.Errorf("web-interface received the signals %q, want none", readNote(t, web, "signals"))
	}
}

func TestStoppingAServiceThatDoesNotRunChangesNothing(t *testing.T) {
	h := startHelper(t, []declaredService{service(t, "migration", "exit", "0")})
	exited := h.waitForState(t, "migration", "exited")

	stopped := h.change(t, "stop", "migration")

	if stopped.State != "exited" || stopped.ExitCode == nil || *stopped.ExitCode != *exited.ExitCode {
		t.Errorf("service stop = %+v, want the service as it was: %+v", stopped, exited)
	}
}

func TestServiceThatEndsByItselfIsReportedWithItsExitCode(t *testing.T) {
	h := startHelper(t, []declaredService{service(t, "migration", "exit", "3")})
	h.waitForState(t, "migration", "exited")

	got := h.request(t, "service list")

	want := answer{stdout: `{"services":[{"name":"migration","state":"exited","exitCode":3}]}` + "\n"}
	if got != want {
		t.Errorf("service list = %v, want %v", got, want)
	}
}

func TestServiceThatIgnoresSIGTERMIsKilledAfterTheStopTimeout(t *testing.T) {
	dir := t.TempDir()
	h := startHelper(t, []declaredService{service(t, "database", "stubborn", dir)}, "--stop-timeout", "200ms")
	readNote(t, dir, "ready")
	pid := h.status(t, "database").PID

	stopped := h.change(t, "stop", "database")

	const sigkill = 9
	if stopped.State != "stopped" || stopped.Signal != sigkill || stopped.ExitCode != nil {
		t.Errorf("service stop = %+v, want the service stopped by signal %d", stopped, sigkill)
	}
	if processExists(pid) {
		t.Errorf("process %d of the stopped service still exists", pid)
	}
	if got := readNote(t, dir, "signals"); got != "terminated" {
		t.Errorf("the service received the signals %q before it was killed, want SIGTERM", got)
	}
}

func TestServiceGroupIsKilledAfterTheStopTimeout(t *testing.T) {
	dir := t.TempDir()
	h := startHelper(t, []declaredService{service(t, "database", "stubborn-family", dir)}, "--stop-timeout", "200ms")
	readNote(t, dir, "ready")
	worker := processOf(t, "worker", dir)

	h.change(t, "stop", "database")

	eventually(t, fmt.Sprintf("process %d, which the service started, is gone", worker), func() bool {
		return !processExists(worker)
	})
}

// The helper kills processes left in a service's process group when the
// service ends, whether on request or by itself.
func TestServiceGroupIsKilledWhenTheServiceEnds(t *testing.T) {
	t.Run("a service that was stopped", func(t *testing.T) {
		dir := t.TempDir()
		h := startHelper(t, []declaredService{service(t, "database", "family", dir)})
		readNote(t, dir, "ready")
		worker := processOf(t, "worker", dir)

		stopped := h.change(t, "stop", "database")

		if stopped.State != "stopped" || stopped.ExitCode == nil || *stopped.ExitCode != 0 {
			t.Errorf("service stop = %+v, want the service stopped, with exit code 0", stopped)
		}
		eventually(t, fmt.Sprintf("process %d, which the service started, is gone", worker), func() bool {
			return !processExists(worker)
		})
	})
	t.Run("a service that ended by itself", func(t *testing.T) {
		dir := t.TempDir()
		h := startHelper(t, []declaredService{service(t, "careless", "abandon", dir)})
		bystander := processOf(t, "bystander", dir)

		note(dir, "leave", "")
		h.waitForState(t, "careless", "exited")

		eventually(t, fmt.Sprintf("process %d, which the service started, is gone", bystander), func() bool {
			return !processExists(bystander)
		})
	})
}

// A request to start a service that is being stopped waits for the end of
// the process. Each of the two requests is answered with what it did.
func TestStopAndStartAtTheSameTimeAreEachAnsweredWithTheirOwnResult(t *testing.T) {
	dir := t.TempDir()
	h := startHelper(t, []declaredService{service(t, "database", "stubborn", dir)}, "--stop-timeout", "300ms")
	for round := range 5 {
		readNote(t, dir, "ready")
		before := h.status(t, "database").PID
		if err := os.Remove(dir + "/ready"); err != nil {
			t.Fatal(err)
		}
		stopping, starting := h.connectWithManagementKey(t), h.connectWithManagementKey(t)
		type stopResult struct {
			reply answer
			err   error
		}
		stop := make(chan stopResult, 1)
		go func() {
			reply, err := sendRequest(stopping, "service stop database")
			stop <- stopResult{reply, err}
		}()
		h.waitForLine(t, fmt.Sprintf(`prompt-jail-helper: stopping service "database": sending SIGTERM to process %d`, before))

		started := requestOver(t, starting, "service start database")
		var stopped answer
		select {
		case result := <-stop:
			if result.err != nil {
				t.Fatalf("round %d: service stop: %v", round, result.err)
			}
			stopped = result.reply
		case <-time.After(patience):
			t.Fatalf("round %d: service stop did not finish within %v", round, patience)
		}

		if want := (answer{stdout: `{"name":"database","state":"stopped","signal":9}` + "\n"}); stopped != want {
			t.Fatalf("round %d: service stop = %v, want %v", round, stopped, want)
		}
		var status serviceStatus
		decode(t, started.stdout, &status)
		if started.exitStatus != 0 || status.State != "running" || status.PID == before {
			t.Fatalf("round %d: service start = %v, want the service running as a new process, not as %d", round, started, before)
		}
	}
}

func TestServiceThatCannotBeStartedIsReportedAsFailed(t *testing.T) {
	missing := t.TempDir() + "/no-such-program"
	notExecutable := writeFile(t, t.TempDir(), "program", []byte("#!/bin/sh\n"), 0o644)
	folder := t.TempDir()
	for _, tc := range []struct {
		name    string
		service declaredService
		want    string
	}{
		{
			name:    "program that does not exist",
			service: declaredService{Name: "broken", Command: []string{missing}, User: currentUser(t)},
			want:    `the program "` + missing + `" does not exist`,
		},
		{
			name:    "program that is not marked as executable",
			service: declaredService{Name: "broken", Command: []string{notExecutable}, User: currentUser(t)},
			want:    `the file "` + notExecutable + `" is not marked as executable; if it is the intended program, give it execute permission`,
		},
		{
			name:    "program that is a folder",
			service: declaredService{Name: "broken", Command: []string{folder}, User: currentUser(t)},
			want:    `"` + folder + `" is not a program: it is not a regular file`,
		},
		{
			name:    "user that does not exist",
			service: declaredService{Name: "broken", Command: fakeServiceCommand("exit", "0"), User: "no-such-user-in-any-test"},
			want:    `the user "no-such-user-in-any-test" does not exist`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			h := startHelper(t, []declaredService{tc.service, service(t, "database", "serve", dir)})

			broken := h.status(t, "broken")

			if broken.State != "failed" || broken.Error != tc.want || broken.PID != 0 {
				t.Errorf("broken = %+v, want it failed with the error %q", broken, tc.want)
			}
			if database := h.status(t, "database"); database.State != "running" {
				t.Errorf("database = %+v, want it running although another service failed", database)
			}

			again := h.request(t, "service start broken")

			want := answer{
				stderr:     `prompt-jail-helper: service "broken" could not be started: ` + tc.want + "\n",
				exitStatus: 1,
			}
			if again != want {
				t.Errorf("service start broken = %v, want %v", again, want)
			}
		})
	}
	t.Run("another user, while the helper does not run as root", func(t *testing.T) {
		if os.Getuid() == 0 {
			t.Skip("the tests run as root, who can start a service as any user")
		}
		h := startHelper(t, []declaredService{{Name: "broken", Command: fakeServiceCommand("exit", "0"), User: "root"}})

		broken := h.status(t, "broken")

		want := `the helper does not run as root, so it cannot start a service as user "root"`
		if broken.State != "failed" || broken.Error != want {
			t.Errorf("broken = %+v, want it failed with the error %q", broken, want)
		}
	})
}

// The helper cannot see everything that keeps a program from running. What
// shows only when the program is run is found after the start: the request
// to start the service is answered with a running process, and a moment
// later the service has failed, with the reason.
func TestProgramThatFailsOnlyWhenItIsRunLeavesTheServiceFailed(t *testing.T) {
	notAProgram := writeFile(t, t.TempDir(), "program", []byte("neither a script nor a program\n"), 0o755)
	h := startHelper(t, []declaredService{{Name: "broken", Command: []string{notAProgram}, User: currentUser(t)}})

	broken := h.waitForState(t, "broken", "failed")

	want := `the program "` + notAProgram + `" could not be run: exec format error`
	if broken.Error != want || broken.ExitCode != nil || broken.PID != 0 {
		t.Errorf("broken = %+v, want it failed with the error %q", broken, want)
	}
	h.waitForLine(t, `prompt-jail-helper: service "broken" could not be started: `+want)

	again := h.change(t, "start", "broken")

	if again.State != "running" || again.PID == 0 {
		t.Errorf("service start = %+v, want a running process: the helper cannot know yet that the program will not run", again)
	}
	h.waitForState(t, "broken", "failed")
}

// A service writes to pipes that the helper reads, not to the output of
// the helper itself. With the output of the helper in its hands, a service
// could halt it, for example where it is a terminal, and the helper and
// every other service with it.
func TestServiceDoesNotHoldTheOutputOfTheHelper(t *testing.T) {
	dir := t.TempDir()
	h := startHelper(t, []declaredService{service(t, "database", "serve", dir)})
	readNote(t, dir, "ready")
	// What an open file is shows as the target of its link in /proc.
	of := func(pid, number int) string {
		target, err := os.Readlink(fmt.Sprintf("/proc/%d/fd/%d", pid, number))
		if err != nil {
			t.Fatal(err)
		}
		return target
	}
	service := h.status(t, "database").PID

	for number, name := range map[int]string{1: "stdout", 2: "stderr"} {
		ofHelper, ofService := of(h.pid(), number), of(service, number)
		if ofService == ofHelper || !strings.HasPrefix(ofService, "pipe:") {
			t.Errorf("the %s of the service is %s and that of the helper %s, want the service to write to a pipe of its own", name, ofService, ofHelper)
		}
	}
	if stdin := of(service, 0); stdin != "/dev/null" {
		t.Errorf("the stdin of the service is %s, want /dev/null", stdin)
	}
}

// Whatever started the helper may have left files open in it. A service
// must not get them.
func TestServiceGetsNoOpenFileOfTheHelper(t *testing.T) {
	dir := t.TempDir()
	secret, err := os.Open(writeFile(t, t.TempDir(), "left-open", []byte("not for a service\n"), 0o600))
	if err != nil {
		t.Fatal(err)
	}
	defer secret.Close()
	leftOpen = []*os.File{secret, secret, secret, secret, secret, secret}
	defer func() { leftOpen = nil }()

	startHelper(t, []declaredService{service(t, "database", "serve", dir)})

	if files := readNote(t, dir, "open-files"); strings.Contains(files, secret.Name()) {
		t.Errorf("the service has these files open, the one left open in the helper among them:\n%s", files)
	}
}

// What the services print reaches the output of the helper.
func TestOutputOfAServiceAppearsInTheOutputOfTheHelper(t *testing.T) {
	h := startHelper(t, []declaredService{service(t, "greeter", "say", "hello from a service")})

	h.waitForLine(t, "hello from a service")
}

// The helper must go on when its output is stuck: when nothing reads it
// any more but it is still open, so that every write to it would wait.
func TestHelperGoesOnWhenItsOutputIsStuck(t *testing.T) {
	for _, where := range everyPlace {
		t.Run(where.String(), func(t *testing.T) {
			quiet, chatty := t.TempDir(), t.TempDir()
			h := startHelperIn(t, where, []declaredService{
				service(t, "database", "serve", quiet),
				service(t, "chatterbox", "chatter", chatty),
			}, "--stop-timeout", "1s")
			readNote(t, quiet, "ready")
			client := h.connectWithManagementKey(t)

			h.stopReadingButKeepOpen()
			// The chatterbox fills the pipe to the tests, and then
			// everything the helper keeps in memory for its output.
			time.Sleep(500 * time.Millisecond)

			// Each of these makes the helper write lines of its own.
			if got := requestOver(t, client, "service stop database"); got.exitStatus != 0 {
				t.Fatalf("service stop database = %v, want exit status 0", got)
			}
			if got := requestOver(t, client, "service start database"); got.exitStatus != 0 {
				t.Fatalf("service start database = %v, want exit status 0", got)
			}
			h.signal(syscall.SIGTERM)
			if code := h.waitForEnd(t); code != 0 {
				t.Errorf("the helper ended with exit code %d, want 0", code)
			}
		})
	}
}

func TestRequestForAServiceThatIsNotDeclaredIsRefused(t *testing.T) {
	h := startHelper(t, []declaredService{service(t, "database", "serve", t.TempDir())})
	for _, request := range []string{"service start web-interface", "service stop web-interface"} {
		t.Run(request, func(t *testing.T) {
			got := h.request(t, request)

			want := answer{
				stderr:     `prompt-jail-helper: no service is called "web-interface"; "service list" names the services` + "\n",
				exitStatus: 3,
			}
			if got != want {
				t.Errorf("%s = %v, want %v", request, got, want)
			}
		})
	}
}
