//go:build linux && !android && (amd64 || arm64)

package helper

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
	"strconv"
	"syscall"
	"time"
)

// servicePath is the PATH a service starts with: the folders in which a
// Linux distribution keeps its programs.
const servicePath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// started is a process that the helper started for a service.
type started struct {
	pid int
	// problem is the reading end of the pipe through which the launcher
	// says why it could not turn into the program. See launch.go.
	problem *os.File
}

// preparedProcess holds everything the launcher needs from the account
// database. It owns no files that need closing if shutdown intervenes.
type preparedProcess struct {
	service    declaration
	account    *user.User
	credential *syscall.Credential
}

// prepareProcess can wait on the account database or a mounted file
// system. It reads only the immutable declaration and runs without the lock.
func prepareProcess(service declaration, check programCheck) (preparedProcess, error) {
	account, err := user.Lookup(service.User)
	var unknown user.UnknownUserError
	switch {
	case errors.As(err, &unknown):
		return preparedProcess{}, fmt.Errorf("the user %q does not exist", service.User)
	case err != nil:
		return preparedProcess{}, fmt.Errorf("the user %q could not be looked up: %w", service.User, err)
	}
	credential, err := credentialOf(account, os.Geteuid())
	if err != nil {
		return preparedProcess{}, err
	}
	if err := check(service); err != nil {
		return preparedProcess{}, err
	}
	return preparedProcess{service, account, credential}, nil
}

// startProcess starts the process of a service.
//
// The process runs as the service's user, in the folder "/", with an
// environment that names only that user. The helper does not hand on its
// own environment, which is root's. The process reads nothing from stdin
// and writes to the two pipes of output, which the helper copies to its own
// stdout and stderr; output.go says why the service does not get those.
//
// The process starts a session of its own. A session is how Linux groups
// the processes of one login; a new one separates the service from the
// helper's terminal, if it has one. The process also leads a process group
// of its own. The helper can signal the whole group, which reaches the
// leader and any descendants that are in that group. The leader of a
// session cannot leave its group.
//
// The helper starts the process through a launcher; launch.go says why.
func (p preparedProcess) startProcess(output [2]*os.File) (started, error) {
	nothing, err := os.Open(os.DevNull)
	if err != nil {
		return started{}, err
	}
	defer nothing.Close()
	problem, tell, err := os.Pipe()
	if err != nil {
		return started{}, err
	}
	// The launcher holds the writing end from here on; the helper's own
	// must be closed, or the pipe would never end.
	defer tell.Close()
	process, err := os.StartProcess(ownProgram, launcherArguments(p.service, p.credential), &os.ProcAttr{
		Dir: "/",
		Env: []string{
			"PATH=" + servicePath,
			"HOME=" + p.account.HomeDir,
			"USER=" + p.account.Username,
			"LOGNAME=" + p.account.Username,
		},
		// The numbers of these files in the new process are their places in
		// the list: stdin, stdout, stderr, and problemPipe.
		Files: []*os.File{nothing, output[0], output[1], tell},
		Sys:   &syscall.SysProcAttr{Setsid: true},
	})
	if err != nil {
		problem.Close()
		return started{}, fmt.Errorf("the launcher could not be started: %w", err)
	}
	pid := process.Pid
	// The helper follows the process by its ID and cleans it up itself.
	// Release gives back what Go holds for the process, and nothing else.
	process.Release()
	return started{pid: pid, problem: problem}, nil
}

// launchProblem returns what the launcher of an ended process said about
// why it could not turn into its program, or the empty text. It closes the
// pipe.
func (s started) launchProblem() string {
	defer s.problem.Close()
	// The process has ended, so nothing holds the writing end any more and
	// the read cannot wait. The time limit is a second line of defence.
	s.problem.SetReadDeadline(time.Now().Add(time.Second))
	said, _ := io.ReadAll(io.LimitReader(s.problem, longestProblem))
	return string(said)
}

// programCheck checks a service's executable without starting it. It must
// be safe to run for different services at the same time.
type programCheck func(declaration) error

// checkProgram reports what the helper can see is wrong with the program
// of a service before it starts the launcher. What only shows when the
// service's user runs the program, such as a folder that user may not
// enter, is reported by the launcher.
func checkProgram(service declaration) error {
	program := service.Command[0]
	info, err := os.Stat(program)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("the program %q does not exist", program)
	case err != nil:
		return fmt.Errorf("the program cannot be looked at: %w", err)
	case !info.Mode().IsRegular():
		return fmt.Errorf("%q is not a program: it is not a regular file", program)
	case info.Mode().Perm()&0o111 == 0:
		return fmt.Errorf("the file %q is not marked as executable; if it is the intended program, give it execute permission", program)
	}
	return nil
}

// credentialOf returns the user, group and further groups that a process of
// the account runs with, for a helper that runs as the user with the ID
// helperUID. It returns nil when the helper runs as the account's user
// without being root: such a process runs as its parent does, and nothing
// has to change.
//
// Only root can start a process as another user. The helper runs as root in
// an agent container; where it does not, it can start services as its own
// user alone.
func credentialOf(account *user.User, helperUID int) (*syscall.Credential, error) {
	uid, err := strconv.ParseUint(account.Uid, 10, 32)
	if err != nil {
		return nil, fmt.Errorf("the user %q has the user ID %q, which is not a number", account.Username, account.Uid)
	}
	gid, err := strconv.ParseUint(account.Gid, 10, 32)
	if err != nil {
		return nil, fmt.Errorf("the user %q has the group ID %q, which is not a number", account.Username, account.Gid)
	}
	if helperUID != 0 {
		if uint64(helperUID) == uid {
			return nil, nil
		}
		return nil, fmt.Errorf("the helper does not run as root, so it cannot start a service as user %q", account.Username)
	}
	// The groups of the account replace those of root: without them, the
	// service would keep every group that root is in.
	groupIDs, err := account.GroupIds()
	if err != nil {
		return nil, fmt.Errorf("the groups of the user %q could not be looked up: %w", account.Username, err)
	}
	credential := &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}
	for _, id := range groupIDs {
		group, err := strconv.ParseUint(id, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("the user %q has the group ID %q, which is not a number", account.Username, id)
		}
		credential.Groups = append(credential.Groups, uint32(group))
	}
	return credential, nil
}
