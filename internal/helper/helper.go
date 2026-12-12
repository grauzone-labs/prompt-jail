//go:build linux && !android && (amd64 || arm64)

// Package helper is the prompt-jail helper: the program that runs as the
// first process in the agent container of a sandbox (ADR 0006).
//
// The helper has three duties:
//
//   - It supervises services: the programs that the definitions of the
//     installed components declare to run for as long as the sandbox runs.
//     It starts them when it starts, each as the user its declaration
//     names, stops and starts them on request, and reports their state.
//     servicesfile.go reads the declarations, services.go holds the
//     services, process.go and launch.go start a process.
//   - It does what the first process of a Linux system must do. It cleans
//     up every child process that has ended, its own and those whose parent
//     ended before them, and it acts on the signals it receives: it stops
//     the services and ends, or it passes the signal on to them. The loop
//     at the end of runHelper, and cleanUp in services.go.
//   - It serves the management endpoint: an SSH server that accepts the
//     sandbox's management key only and answers requests about services.
//     endpoint.go and requests.go.
//
// In a sandbox, the helper runs as root and agents run as ordinary users.
// Agents can signal services that run as their own user and connect to the
// management endpoint. The endpoint accepts requests only from clients
// that prove they hold the management key.
// For write protection of the services and management key files, see
// readProtectedFile in files.go.
// A service, whoever controls it, gets nothing of the helper's own: not its
// environment, not its open files, not its output (output.go).
//
// The helper is built for Linux on amd64 and arm64.
package helper

import (
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"os/signal"
	"runtime/debug"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"

	"github.com/grauzone-labs/prompt-jail/internal/version"
)

// Exit codes of the helper. They mean what the exit codes of prompt-jail
// mean.
const (
	exitOK      = 0
	exitFailure = 1 // startup failed, an internal error occurred or writing help or version failed
	exitUsage   = 2 // the command line was not understood; nothing ran
)

// issueTracker is where users report a bug in prompt-jail.
const issueTracker = "https://github.com/grauzone-labs/prompt-jail/issues"

// Main runs the helper with the command line in args, without the program
// name, and returns the process exit code. It returns when the helper was
// told to end and has stopped its services.
func Main(args []string, stdout, stderr io.Writer) (code int) {
	defer func() {
		// A Go program that panics ends with exit code 2, which here means a
		// command line that was not understood. A panic is a failure.
		if cause := recover(); cause != nil {
			reportBug(stderr, cause)
			code = exitFailure
		}
	}()
	parsed, help, err := parseOptions(args)
	var usage *usageError
	switch {
	case errors.As(err, &usage):
		fmt.Fprintf(stderr, "prompt-jail-helper: %s\nRun \"prompt-jail-helper --help\" for usage.\n", harmlessLine(err.Error()))
		return exitUsage
	case parsed.help:
		return exitCodeOfWrite(io.WriteString(stdout, help))
	case parsed.version:
		return exitCodeOfWrite(fmt.Fprintf(stdout, "prompt-jail-helper %s\n", harmlessLine(version.String())))
	}

	// From here on the helper works, and nothing writes to its output
	// directly any more; output.go says why.
	output := [2]*sink{newSink(stdout), newSink(stderr)}
	log := func(format string, args ...any) {
		fmt.Fprintln(output[1], "prompt-jail-helper: "+harmlessLine(fmt.Sprintf(format, args...)))
	}
	config := serviceConfig{stopTimeout: parsed.stopTimeout, log: log, check: checkProgram}
	if err := runHelper(parsed, output, config); err != nil {
		code = exitFailure
	}
	return code
}

// reportBug records the stack in the goroutine where the panic occurred.
func reportBug(stderr io.Writer, cause any) {
	fmt.Fprintf(stderr, "prompt-jail-helper: internal error: %s\nThis is a bug in prompt-jail. Please report it at %s with the lines below.\n%s",
		harmlessLine(fmt.Sprint(cause)), issueTracker, debug.Stack())
}

// exitCodeOfWrite returns the exit code for help or version: whether it
// could be written. It takes what a write returns.
func exitCodeOfWrite(_ int, err error) int {
	if err != nil {
		return exitFailure
	}
	return exitOK
}

// forwardQueueSize limits the backlog of signals for running services.
const forwardQueueSize = 32

// runHelper starts services one at a time, then serves the management
// endpoint if enabled. The signal loop stays active even when a service's
// account or program check is blocked.
// The SIGCHLD handler keeps cleaning up children while the services stop.
// output holds the helper's stdout and stderr.
func runHelper(parsed options, output [2]*sink, config serviceConfig) (runErr error) {
	log := config.log
	var listener net.Listener
	defer func() {
		if runErr != nil {
			log("%v", runErr)
		}
		for _, stream := range output {
			stream.flush()
		}
		// Keep the address bound through service shutdown and output drain.
		if listener != nil {
			listener.Close()
		}
	}()

	// Validate the files and address before the first launch.
	declarations, err := loadServices(parsed.servicesFile)
	if err != nil {
		return err
	}
	if err := keepOpenFilesFromServices(); err != nil {
		return err
	}
	// The two pipes that the services write to. The helper copies what
	// arrives to its own output until the last writer has closed a pipe.
	var pipes [2]*os.File
	var copied [2]chan struct{}
	for i := range pipes {
		reading, writing, err := os.Pipe()
		if err != nil {
			return err
		}
		pipes[i], copied[i] = writing, make(chan struct{})
		go output[i].copyFrom(reading, copied[i])
	}
	defer func() {
		// The services have ended. Close the helper's ends of the pipes and
		// give what the services wrote last a moment to arrive.
		for _, pipe := range pipes {
			pipe.Close()
		}
		arrived := time.After(flushTime)
		for _, done := range copied {
			select {
			case <-done:
			case <-arrived:
				return
			}
		}
	}()

	supervised := newServices(declarations, pipes, config)
	var management *endpoint
	if parsed.managementListen != "" {
		managementKey, err := loadManagementKey(parsed.managementKeyFile)
		if err != nil {
			return err
		}
		if management, err = newEndpoint(managementKey, supervised.answerRequest, log); err != nil {
			return fmt.Errorf("management endpoint: %w", err)
		}
		if listener, err = net.Listen("tcp", parsed.managementListen); err != nil {
			return fmt.Errorf("management endpoint: %w", err)
		}
	}
	if err := adoptOrphans(); err != nil {
		return err
	}

	// Linux sends a process the signal SIGCHLD when one of its child
	// processes has ended. The helper asks for it, and for the signals
	// below, before it starts the first process, so that it misses none.
	supervised.watchChildren()

	// Go drops a signal when the channel for it is full. The first stop
	// ends the helper, so one place is enough. Keep it separate so a
	// burst of forwarded signals cannot fill that place.
	// Podman sends SIGTERM to stop the container. LXC on Proxmox sends
	// SIGPWR for shutdown and SIGINT for a restart.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT, syscall.SIGPWR)
	forward := make(chan os.Signal, forwardQueueSize)
	signal.Notify(forward, syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGUSR1, syscall.SIGUSR2, syscall.SIGPIPE)

	if len(supervised.declared) == 0 {
		log("no service is declared")
	}
	// One slot keeps launches in order while this loop handles signals.
	// The first launch can start now. Each launch returns the slot for
	// the next step. The buffer lets it finish even after shutdown.
	// A nil result allows the next step. Only a bug ends startup.
	launchSlot := make(chan error, 1)
	launchSlot <- nil
	remaining := supervised.declared
	var stopping os.Signal
	for stopping == nil {
		select {
		case stopping = <-stop:
		case sig := <-forward:
			// A broken output pipe must not end the first process.
			if sig != syscall.SIGPIPE {
				supervised.passOn(sig.(syscall.Signal))
			}
		case err := <-launchSlot:
			if err != nil {
				return err
			}
			// Prefer a stop already queued when the last step finished.
			select {
			case stopping = <-stop:
				continue
			default:
			}
			if len(remaining) != 0 {
				service := remaining[0]
				remaining = remaining[1:]
				go func() {
					launchSlot <- launchAtStartup(supervised, service, output[1])
				}()
			} else if listener != nil {
				go management.serve(listener)
				log("management endpoint listens on %v with host key %s", listener.Addr(), ssh.FingerprintSHA256(management.hostKey))
			}
		}
	}
	// Only the services get time to end. When the first process exits,
	// Linux kills all processes left in the agent container.
	supervised.shutDown(stopping.(syscall.Signal))
	return nil
}

// launchAtStartup runs outside Main's panic handler. Preserve its bug
// report and failure exit code. An ordinary failure to start one service
// is already recorded by startService and does not stop other launches.
func launchAtStartup(s *services, service *service, stderr io.Writer) (err error) {
	defer func() {
		if cause := recover(); cause != nil {
			reportBug(stderr, cause)
			err = fmt.Errorf("startup aborted while starting service %q", service.Name)
		}
	}()
	s.startService(service)
	return nil
}

// keepOpenFilesFromServices makes sure that a process the helper starts
// gets no open file that the helper was started with, beyond stdin, stdout
// and stderr. Whatever started the helper may have left files open that
// are not meant for a service. Linux closes a file that is marked
// "close on exec" when a process turns into another program; the files Go
// opens itself are marked that way already.
func keepOpenFilesFromServices() error {
	const firstOther = 3 // the numbers 0 to 2 are stdin, stdout and stderr
	if err := unix.CloseRange(firstOther, math.MaxUint32, unix.CLOSE_RANGE_CLOEXEC); err == nil {
		return nil
	}
	// A Linux older than 5.11, or a container that does not allow the call.
	return markOpenFilesCloseOnExec(firstOther)
}

// markOpenFilesCloseOnExec marks every open file with the number first or
// a higher one as "close on exec", one by one.
func markOpenFilesCloseOnExec(first int) error {
	// The folder lists the open files of this process by their numbers.
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return fmt.Errorf("the open files of the helper cannot be listed: %w", err)
	}
	for _, entry := range entries {
		number, err := strconv.Atoi(entry.Name())
		if err != nil || number < first {
			continue
		}
		// A file that is gone by now was the one that listed the folder.
		if _, err := unix.FcntlInt(uintptr(number), unix.F_SETFD, unix.FD_CLOEXEC); err != nil && !errors.Is(err, unix.EBADF) {
			return fmt.Errorf("open file %d cannot be kept from the services: %w", number, err)
		}
	}
	return nil
}

// adoptOrphans makes the helper the parent of every process below it whose
// own parent has ended, so that it can clean them up. The first process of
// a container, the one with the process ID 1, is that parent anyway. A
// helper that is started in another place, as in the tests of this package,
// asks Linux for the same role over the processes it started; Linux calls
// that role "child subreaper".
func adoptOrphans() error {
	if os.Getpid() == 1 {
		return nil
	}
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("the helper is not the first process and could not take over its duties: prctl: %w", err)
	}
	return nil
}

// loadManagementKey reads the management key from its file.
func loadManagementKey(path string) (ssh.PublicKey, error) {
	content, err := readProtectedFile(path)
	if err != nil {
		return nil, fmt.Errorf("management key: %w", err)
	}
	key, err := parseManagementKey(content)
	if err != nil {
		return nil, fmt.Errorf("management key %s: %w", path, err)
	}
	return key, nil
}
