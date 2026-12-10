//go:build linux && !android && (amd64 || arm64)

package helper

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// The helper does not start the program of a service directly. It starts
// itself a second time, as a launcher, and the launcher becomes the
// service's user and then turns into the program.
//
// The reason is how Go starts a process: the helper pauses until the new
// process has turned into a program. If that process changed its user
// first, a process of that user, an agent for example, could send it the
// signal SIGSTOP, which halts a process until another signal lets it go
// on, and so hold the helper in its pause, and the agent container with it.
//
// So the process that the helper waits for changes nothing. It is root,
// like the helper, and no process of another user may send it a signal. It
// turns into the helper's own program, started as launcher, and at that
// moment the pause of the helper is over. Everything in launch happens
// after it. A signal can then halt the launcher, which is one service of
// that user, and nothing else.

// launcherName is the name under which the helper starts itself as a
// launcher: the first word of the launcher's command line. No command line
// that a person types has it.
const launcherName = "prompt-jail-helper: start a service"

// ownProgram is the program of the running process: the helper.
const ownProgram = "/proc/self/exe"

// problemPipe is the number of the open file through which a launcher
// tells the helper why it could not turn into the program of its service.
// It follows stdin, stdout and stderr, which have the numbers 0 to 2.
const problemPipe = 3

// longestProblem is how many bytes of a launcher's problem the helper reads.
const longestProblem = 4 << 10

// exitNotLaunched is the exit code of a launcher that could not turn into
// the program of its service. Shells use 126 for a program that was found
// and could not be run.
const exitNotLaunched = 126

// The launcher takes the place of the whole program, also in the tests of
// this package, where the helper is the test program: it runs before main.
func init() {
	if len(os.Args) == 0 || os.Args[0] != launcherName {
		return
	}
	// The pipe is for the launcher alone. Marked like this, Linux closes
	// it when the launcher turns into the program, so the service never
	// holds it, and the helper sees that the launcher is done with it.
	syscall.CloseOnExec(problemPipe)
	problem := os.NewFile(problemPipe, "problem pipe")
	if err := launch(os.Args[1:]); err != nil {
		fmt.Fprint(problem, err)
	}
	os.Exit(exitNotLaunched)
}

// launcherArguments returns the command line with which the helper starts
// itself as the launcher of a service.
func launcherArguments(service declaration, credential *syscall.Credential) []string {
	return append([]string{launcherName, encodeCredential(credential)}, service.Command...)
}

// launch is the launcher. args are the user to become and the program with
// its arguments. It only returns when it failed.
func launch(args []string) error {
	if len(args) < 2 {
		return errors.New("the launcher got no program")
	}
	program := args[1:]
	credential, err := decodeCredential(args[0])
	if err != nil {
		return err
	}
	if credential != nil {
		if err := become(credential); err != nil {
			return err
		}
	}
	// Exec replaces this process with the program. The process keeps its
	// ID, so the helper follows the service under the ID of the launcher.
	err = syscall.Exec(program[0], program, os.Environ())
	return fmt.Errorf("the program %q could not be run: %w", program[0], err)
}

// become replaces the launcher's user, group and supplementary groups
// with the declared service's credentials before running the program.
func become(credential *syscall.Credential) error {
	groups := make([]int, 0, len(credential.Groups))
	for _, group := range credential.Groups {
		groups = append(groups, int(group))
	}
	uid, gid := int(credential.Uid), int(credential.Gid)
	// The order matters: only root may change groups, so the user changes
	// last.
	if err := syscall.Setgroups(groups); err != nil {
		return fmt.Errorf("set the groups: %w", err)
	}
	if err := syscall.Setgid(gid); err != nil {
		return fmt.Errorf("set the group: %w", err)
	}
	if err := syscall.Setuid(uid); err != nil {
		return fmt.Errorf("set the user: %w", err)
	}
	if syscall.Getuid() != uid || syscall.Geteuid() != uid || syscall.Getgid() != gid || syscall.Getegid() != gid {
		return errors.New("the process did not become the service's user")
	}
	return nil
}

// encodeCredential writes a credential as one word of a command line:
// "<user ID>:<group ID>:<further group IDs, with commas>". The empty word
// stands for no credential: the process stays what it is.
func encodeCredential(credential *syscall.Credential) string {
	if credential == nil {
		return ""
	}
	groups := make([]string, 0, len(credential.Groups))
	for _, group := range credential.Groups {
		groups = append(groups, strconv.FormatUint(uint64(group), 10))
	}
	return fmt.Sprintf("%d:%d:%s", credential.Uid, credential.Gid, strings.Join(groups, ","))
}

// decodeCredential reads what encodeCredential wrote.
func decodeCredential(word string) (*syscall.Credential, error) {
	if word == "" {
		return nil, nil
	}
	parts := strings.Split(word, ":")
	if len(parts) != 3 {
		return nil, fmt.Errorf("the launcher got the user %q, which it does not understand", word)
	}
	ids := []string{parts[0], parts[1]}
	if parts[2] != "" {
		ids = append(ids, strings.Split(parts[2], ",")...)
	}
	numbers := make([]uint32, 0, len(ids))
	for _, id := range ids {
		number, err := strconv.ParseUint(id, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("the launcher got the user %q, which it does not understand", word)
		}
		numbers = append(numbers, uint32(number))
	}
	return &syscall.Credential{Uid: numbers[0], Gid: numbers[1], Groups: numbers[2:]}, nil
}
