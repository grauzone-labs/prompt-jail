//go:build linux && !android && (amd64 || arm64)

package helper_test

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// longestLife is how long a fake service or a process it started lives at
// most. No test takes that long; the limit only makes sure that nothing is
// left running when a test goes wrong.
const longestLife = 2 * time.Minute

// fakeService is what this test program does when the helper starts it as
// a service. The first word of behaviour chooses how it behaves:
//
//	exit <code>             end at once with the exit code
//	say <text>              print the text to stderr and end
//	chatter <dir>           print to stderr without pause, until killed
//	serve <dir>             run until SIGTERM and note in dir what happens
//	stubborn <dir>          like serve, but do not end on SIGTERM
//	family <dir>            like serve, after starting a worker process
//	stubborn-family <dir>   like stubborn, after starting a worker process
//	worker <dir>            the process that the two families start
//	abandon <dir>           start a bystander process, then end when the
//	                        file "leave" appears in dir
//	abandon-outsider <dir>  start an outsider process, then end
//	bystander <dir>         the process that abandon leaves behind
//	outsider <dir>          the process that abandon-outsider leaves behind;
//	                        it runs in a session of its own, and with that
//	                        outside the process group of the service
//
// A worker and a bystander run until they are killed. An outsider runs
// until the file "release" appears in dir.
//
// serve and stubborn write these files into dir: "environment", "user",
// "folder" and "open-files" describe how the service was started; "signals"
// lists the signals it received; "ready" appears last, when the service is
// ready to receive signals.
func fakeService(behaviour []string) int {
	time.AfterFunc(longestLife, func() { os.Exit(3) })
	if len(behaviour) != 2 {
		fmt.Fprintf(os.Stderr, "fake service: unknown behaviour %q\n", behaviour)
		return 2
	}
	mode, dir := behaviour[0], behaviour[1]
	// startBeside starts this test program again with another behaviour.
	startBeside := func(behaviour string, attributes *syscall.SysProcAttr) int {
		child := exec.Command(testProgram(), runAsService, behaviour, dir)
		child.SysProcAttr = attributes
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if err := child.Start(); err != nil {
			fmt.Fprintf(os.Stderr, "fake service: %v\n", err)
			return 2
		}
		return 0
	}
	switch mode {
	case "exit":
		code, err := strconv.Atoi(dir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "fake service: %v\n", err)
			return 2
		}
		return code
	case "say":
		fmt.Fprintln(os.Stderr, dir)
		return 0
	case "chatter":
		line := []byte(strings.Repeat("chatter ", 1024) + "\n")
		for {
			os.Stderr.Write(line)
		}
	case "serve", "stubborn":
		return serve(dir, mode == "stubborn")
	case "family", "stubborn-family":
		if code := startBeside("worker", nil); code != 0 {
			return code
		}
		return serve(dir, mode == "stubborn-family")
	case "abandon":
		if code := startBeside("bystander", nil); code != 0 {
			return code
		}
		for !exists(filepath.Join(dir, "leave")) {
			time.Sleep(2 * time.Millisecond)
		}
		return 0
	case "abandon-outsider":
		return startBeside("outsider", &syscall.SysProcAttr{Setsid: true})
	case "worker", "bystander":
		select {}
	case "outsider":
		for !exists(filepath.Join(dir, "release")) {
			time.Sleep(2 * time.Millisecond)
		}
		return 0
	}
	fmt.Fprintf(os.Stderr, "fake service: unknown behaviour %q\n", behaviour)
	return 2
}

// serve runs until SIGTERM, or for a stubborn service until it is killed.
func serve(dir string, stubborn bool) int {
	// Leave room for the startup test's burst and the final SIGTERM.
	signals := make(chan os.Signal, startupBurst+1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGUSR1, syscall.SIGUSR2)
	folder, _ := os.Getwd()
	note(dir, "environment", strings.Join(os.Environ(), "\n"))
	note(dir, "user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()))
	note(dir, "folder", folder)
	note(dir, "open-files", openFiles())
	note(dir, "ready", "")
	var received []string
	for sig := range signals {
		received = append(received, sig.String())
		note(dir, "signals", strings.Join(received, "\n"))
		if sig == syscall.SIGTERM && !stubborn {
			return 0
		}
	}
	return 0
}

// note writes a file in one step, so that a reader never sees half of it.
func note(dir, name, content string) {
	target := filepath.Join(dir, name)
	draft := target + ".draft"
	if err := os.WriteFile(draft, []byte(content), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "fake service: %v\n", err)
		os.Exit(2)
	}
	if err := os.Rename(draft, target); err != nil {
		fmt.Fprintf(os.Stderr, "fake service: %v\n", err)
		os.Exit(2)
	}
}

// openFiles lists the open files of this process, one per line: the number
// and what the file is.
func openFiles() string {
	entries, _ := os.ReadDir("/proc/self/fd")
	var files []string
	for _, entry := range entries {
		target, _ := os.Readlink("/proc/self/fd/" + entry.Name())
		files = append(files, entry.Name()+" "+target)
	}
	return strings.Join(files, "\n")
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// readNote waits for a file that a fake service writes and returns its
// content.
func readNote(t *testing.T, dir, name string) string {
	t.Helper()
	var content []byte
	eventually(t, "the fake service wrote "+name, func() bool {
		var err error
		content, err = os.ReadFile(filepath.Join(dir, name))
		return err == nil
	})
	return string(content)
}

// waitForNote waits until the file that a fake service writes has the
// content.
func waitForNote(t *testing.T, dir, name, want string) {
	t.Helper()
	var content []byte
	eventually(t, fmt.Sprintf("the fake service wrote %q to %s", want, name), func() bool {
		content, _ = os.ReadFile(filepath.Join(dir, name))
		return string(content) == want
	})
}
