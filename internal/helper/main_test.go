//go:build linux && !android && (amd64 || arm64)

// Most tests in this package run the helper the way an agent container does:
// as a process of its own, with services below it. They watch it from the
// outside: through its management endpoint, through the signals they send
// it, and through what it prints and how it ends.
//
// Some tests run helper code in an isolated test process so they can
// control when a check finishes or a child is collected. See inBothPlaces.
//
// No test needs a container or root. The separate helper is this test
// program itself, started again with the word runAsHelper in front of the
// helper's options; the services it supervises are this test program too,
// started with the word runAsService. So the tests need nothing but Go.
package helper_test

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/grauzone-labs/prompt-jail/internal/helper"
)

const (
	// runAsHelper and runAsService are the first argument of this test
	// program when it is started as the helper or as a service.
	runAsHelper  = "run-as-helper"
	runAsService = "run-as-service"

	// patience is how long a test waits for something that should happen
	// within milliseconds, before it fails.
	patience = 10 * time.Second
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case runAsHelper:
			go endWithTheTests()
			os.Exit(helper.Main(os.Args[2:], os.Stdout, os.Stderr))
		case runAsService:
			os.Exit(fakeService(os.Args[2:]))
		}
	}
	os.Exit(m.Run())
}

// endWithTheTests ends this process, a helper, when the test program that
// started it is gone: after a test run that was killed, no helper stays
// behind. Its services end by themselves, see longestLife.
//
// The stdin of a helper under test is a pipe whose other end only the test
// program holds. Reading from it returns when the test program has ended.
func endWithTheTests() {
	io.Copy(io.Discard, os.Stdin)
	os.Exit(3)
}

// declaredService is one entry of a services file, as the tests write it.
type declaredService struct {
	Name    string   `json:"name"`
	Command []string `json:"command"`
	User    string   `json:"user"`
}

// serviceStatus is what the helper reports about one service, as the tests
// read it.
type serviceStatus struct {
	Name     string `json:"name"`
	State    string `json:"state"`
	PID      int    `json:"pid"`
	ExitCode *int   `json:"exitCode"`
	Signal   int    `json:"signal"`
	Error    string `json:"error"`
}

// fakeServiceCommand returns the command of a service that is this test
// program: how it behaves is in behaviour, see fakeService.
func fakeServiceCommand(behaviour ...string) []string {
	return append([]string{testProgram(), runAsService}, behaviour...)
}

// testProgram returns the path of this test program.
func testProgram() string {
	path, err := os.Executable()
	if err != nil {
		panic(err)
	}
	return path
}

// currentUser returns the name of the user who runs the tests. Without
// root, it is the only user a service can run as.
func currentUser(t *testing.T) string {
	t.Helper()
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	return account.Username
}

// service declares a fake service that runs as the user of the tests.
func service(t *testing.T, name string, behaviour ...string) declaredService {
	t.Helper()
	return declaredService{Name: name, Command: fakeServiceCommand(behaviour...), User: currentUser(t)}
}

// writeFile writes a file into dir and returns its path.
func writeFile(t *testing.T, dir, name string, content []byte, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, content, mode); err != nil {
		t.Fatal(err)
	}
	// WriteFile cannot give more access than the umask of the tests allows.
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

// servicesFile writes a services file that declares services.
func servicesFile(t *testing.T, dir string, services ...declaredService) string {
	t.Helper()
	if services == nil {
		services = []declaredService{}
	}
	content, err := json.Marshal(map[string]any{"services": services})
	if err != nil {
		t.Fatal(err)
	}
	return writeFile(t, dir, "services.json", content, 0o644)
}

// keyPair is a made-up SSH key: nothing outside the test knows it.
type keyPair struct {
	signer ssh.Signer
	// public is the key as one line of an authorized_keys file.
	public []byte
}

func newKeyPair(t *testing.T) keyPair {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	return keyPair{signer: signer, public: ssh.MarshalAuthorizedKey(signer.PublicKey())}
}

// place is where a helper under test runs.
type place int

const (
	// besideOtherProcesses: the helper is a process like any other. It asks
	// Linux for the role of the first process over the processes below it.
	besideOtherProcesses place = iota
	// asProcess1: the helper is process 1 of a process namespace of its
	// own, as it is in an agent container. From inside, the helper and its
	// services see only each other, and their process IDs count from 1; the
	// tests see them under the IDs of the system.
	asProcess1
)

func (p place) String() string {
	if p == asProcess1 {
		return "as process 1"
	}
	return "beside other processes"
}

// attributes returns how a helper is started in this place.
func (p place) attributes() *syscall.SysProcAttr {
	if p != asProcess1 {
		return nil
	}
	// CLONE_NEWPID starts the helper in a new process namespace. Linux
	// allows that to a user other than root only together with a new user
	// namespace, CLONE_NEWUSER: a view of the system's users in which the
	// process may hold rights that it has nowhere else. The two mappings
	// keep the test runner's user and group IDs. Go denies setgroups in
	// this namespace so that unprivileged users can create the mapping.
	// Run the tests as an ordinary user so service launches do not try
	// to change groups.
	return &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWPID,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: os.Getuid(), HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: os.Getgid(), HostID: os.Getgid(), Size: 1}},
	}
}

// requireProcess1 names an environment variable. Set to any value, it makes
// the tests fail, not skip, where the system forbids the namespaces that
// asProcess1 needs: for a system that is known to allow them, such as a CI
// runner, so that a change of the system does not go unnoticed.
const requireProcess1 = "PROMPT_JAIL_TEST_REQUIRE_PROCESS_1"

// skipOrFail deals with a helper that could not be started in this place.
// A system may forbid the namespaces that asProcess1 needs; that is the one
// reason to skip.
func (p place) skipOrFail(t *testing.T, err error) {
	t.Helper()
	// How Linux says no: not permitted, not allowed for this user, the
	// limit of namespaces is zero, or it does not know namespaces.
	forbidden := errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) ||
		errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOSYS)
	if p == asProcess1 && forbidden && os.Getenv(requireProcess1) == "" {
		t.Skipf("this system does not let the tests create a process namespace: %v", err)
	}
	t.Fatalf("start the helper %s: %v", p, err)
}

// leftOpen are files that a test leaves open in the helpers it starts, as
// the files with the numbers 3 and up.
var leftOpen []*os.File

// everyPlace lists the places for the tests of what the first process of an
// agent container must do.
var everyPlace = []place{besideOtherProcesses, asProcess1}

// runToExit runs a short-lived helper or an isolated test in the chosen
// namespace. The deadline only guards against a hung process.
func runToExit(t *testing.T, where place, cmd *exec.Cmd, limit time.Duration) invocation {
	t.Helper()
	cmd.SysProcAttr = where.attributes()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		where.skipOrFail(t, err)
	}
	working := time.AfterFunc(limit, func() { cmd.Process.Kill() })
	err := cmd.Wait()
	if !working.Stop() || (err != nil && cmd.ProcessState.ExitCode() == 0) {
		t.Fatalf("%q did not finish cleanly: %v\n%s%s", cmd.Args, err, stdout.String(), stderr.String())
	}
	return invocation{stdout: stdout.String(), stderr: stderr.String(), exitCode: cmd.ProcessState.ExitCode()}
}

// Isolate signal handling and adoption of orphans from the test runner.
// The child controls when checks finish and when children are collected.
func inBothPlaces(t *testing.T, check func(*testing.T)) {
	t.Helper()
	const child = "PROMPT_JAIL_TEST_SUPERVISION"
	if os.Getenv(child) == t.Name() {
		check(t)
		return
	}
	name := t.Name()
	for _, where := range everyPlace {
		t.Run(where.String(), func(t *testing.T) {
			cmd := exec.Command(testProgram(), "-test.run=^"+name+"$", "-test.timeout=40s")
			if testing.Verbose() {
				cmd.Args = append(cmd.Args, "-test.v")
			}
			cmd.Env = append(os.Environ(), child+"="+name)
			cmd.WaitDelay = time.Second
			got := runToExit(t, where, cmd, 45*time.Second)
			if got.exitCode != 0 {
				t.Fatalf("%s: exit %d\n%s%s", name, got.exitCode, got.stdout, got.stderr)
			}
			if testing.Verbose() {
				t.Log(got.stdout + got.stderr)
			}
		})
	}
}

// helperProcess is a helper that a test started.
type helperProcess struct {
	cmd *exec.Cmd
	// stderr collects what the helper and its services print, read from
	// printed.
	stderr  *output
	printed *os.File
	// ended is closed when the process has ended; exitCode is set by then.
	ended    chan struct{}
	exitCode int
}

// startHelperProcess starts the helper with args and ends it when the test
// is over.
func startHelperProcess(t *testing.T, where place, args ...string) *helperProcess {
	t.Helper()
	cmd := exec.Command(testProgram(), append([]string{runAsHelper}, args...)...)
	// The helper must not hand its own environment on to its services; this
	// variable is how a test finds out.
	cmd.Env = append(os.Environ(), "PROMPT_JAIL_TEST_MARKER=from-the-environment-of-the-helper")
	cmd.SysProcAttr = where.attributes()
	cmd.ExtraFiles = leftOpen
	// See endWithTheTests.
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	// Give the tests their own stderr pipe so cmd.Wait can report the
	// helper's exit independently of the goroutine collecting its output.
	printed, stderr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = stderr
	h := &helperProcess{cmd: cmd, stderr: &output{}, printed: printed, ended: make(chan struct{})}
	err = cmd.Start()
	stderr.Close()
	if err != nil {
		printed.Close()
		where.skipOrFail(t, err)
	}
	go h.stderr.collect(printed)
	go func() {
		cmd.Wait()
		h.exitCode = cmd.ProcessState.ExitCode()
		close(h.ended)
	}()
	t.Cleanup(func() {
		// SIGTERM lets the helper stop its services; SIGKILL is for a
		// helper that does not react.
		h.signal(syscall.SIGTERM)
		select {
		case <-h.ended:
		case <-time.After(patience):
			h.signal(syscall.SIGKILL)
			<-h.ended
		}
		stdin.Close()
		if t.Failed() {
			t.Logf("the helper printed:\n%s", h.stderr.String())
		}
		printed.Close()
	})
	return h
}

// signal sends a signal to the helper, if it still runs.
func (h *helperProcess) signal(sig syscall.Signal) {
	select {
	case <-h.ended:
	default:
		h.cmd.Process.Signal(sig)
	}
}

// stopReading closes the end of the pipe from which the tests read what
// the helper prints. Whatever the helper writes from then on fails.
func (h *helperProcess) stopReading() { h.printed.Close() }

// stopReadingButKeepOpen makes the tests stop reading what the helper
// prints, without closing the pipe. Once the pipe is full, a write to it
// waits without end.
func (h *helperProcess) stopReadingButKeepOpen() { h.stderr.pause() }

// pid returns the process ID of the helper, as the system counts it.
func (h *helperProcess) pid() int { return h.cmd.Process.Pid }

// waitForEnd waits until the helper has ended and returns its exit code.
func (h *helperProcess) waitForEnd(t *testing.T) int {
	t.Helper()
	select {
	case <-h.ended:
		return h.exitCode
	case <-time.After(patience):
		t.Fatalf("the helper did not end; it printed:\n%s", h.stderr.String())
		return -1
	}
}

// waitForLine waits until the helper has printed a line that starts with
// prefix and returns the rest of that line.
func (h *helperProcess) waitForLine(t *testing.T, prefix string) string {
	t.Helper()
	deadline := time.Now().Add(patience)
	for {
		lines := strings.Split(h.stderr.String(), "\n")
		// What stands behind the last line break is a line that the helper
		// has not finished yet.
		for _, line := range lines[:len(lines)-1] {
			if rest, ok := strings.CutPrefix(line, prefix); ok {
				return rest
			}
		}
		select {
		case <-h.ended:
			// What a helper printed last may still be on its way.
			deadline = earlier(deadline, time.Now().Add(time.Second))
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("the helper did not print %q; it printed:\n%s", prefix, h.stderr.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// output collects what a process prints, for readers in other goroutines.
type output struct {
	mu   sync.Mutex
	text bytes.Buffer
	// paused makes collect stop reading.
	paused bool
}

func (o *output) collect(from io.Reader) {
	reader := bufio.NewReader(from)
	for {
		line, err := reader.ReadBytes('\n')
		o.mu.Lock()
		o.text.Write(line)
		paused := o.paused
		o.mu.Unlock()
		if err != nil || paused {
			return
		}
	}
}

func (o *output) pause() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.paused = true
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.String()
}

// managedHelper is a helper that serves its management endpoint.
type managedHelper struct {
	*helperProcess
	// address is where the management endpoint listens.
	address string
	// managementKey is the sandbox's management key.
	managementKey keyPair
	// hostKey is the fingerprint of the key with which the endpoint proves
	// who it is, as the helper printed it.
	hostKey string
}

// startHelper starts a helper beside other processes; see startHelperIn.
func startHelper(t *testing.T, services []declaredService, options ...string) *managedHelper {
	t.Helper()
	return startHelperIn(t, besideOtherProcesses, services, options...)
}

// startHelperIn starts a helper that supervises services and serves its
// management endpoint on a loopback port that the system assigns. It
// returns when the endpoint accepts connections. options are further
// options of the helper.
func startHelperIn(t *testing.T, where place, services []declaredService, options ...string) *managedHelper {
	t.Helper()
	dir := t.TempDir()
	h := &managedHelper{managementKey: newKeyPair(t)}
	args := []string{
		"--services", servicesFile(t, dir, services...),
		"--management-listen", "127.0.0.1:0",
		"--management-key", writeFile(t, dir, "management-key.pub", h.managementKey.public, 0o644),
	}
	h.helperProcess = startHelperProcess(t, where, append(args, options...)...)
	listens := h.waitForLine(t, "prompt-jail-helper: management endpoint listens on ")
	var found bool
	if h.address, h.hostKey, found = strings.Cut(listens, " with host key "); !found {
		t.Fatalf("the helper printed %q, want an address and a host key", listens)
	}
	return h
}

// connect opens an SSH connection to the management endpoint with the
// given ways to authenticate. It accepts the endpoint only under the host
// key that the helper printed.
func (h *managedHelper) connect(auth ...ssh.AuthMethod) (*ssh.Client, error) {
	return ssh.Dial("tcp", h.address, &ssh.ClientConfig{
		User: "prompt-jail",
		Auth: auth,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if got := ssh.FingerprintSHA256(key); got != h.hostKey {
				return fmt.Errorf("the endpoint has the host key %s, but the helper printed %s", got, h.hostKey)
			}
			return nil
		},
		Timeout: patience,
	})
}

// connectWithManagementKey opens a connection the way prompt-jail does.
func (h *managedHelper) connectWithManagementKey(t *testing.T) *ssh.Client {
	t.Helper()
	client, err := h.connect(ssh.PublicKeys(h.managementKey.signer))
	if err != nil {
		t.Fatalf("connect with the management key: %v", err)
	}
	t.Cleanup(func() { client.Close() })
	return client
}

// answer is what the management endpoint answered to one request.
type answer struct {
	stdout     string
	stderr     string
	exitStatus int
}

func (a answer) String() string {
	return fmt.Sprintf("{stdout: %q, stderr: %q, exit status: %d}", a.stdout, a.stderr, a.exitStatus)
}

// request sends one request and closes its connection afterwards.
func (h *managedHelper) request(t *testing.T, request string) answer {
	t.Helper()
	client, err := h.connect(ssh.PublicKeys(h.managementKey.signer))
	if err != nil {
		t.Fatalf("connect with the management key: %v", err)
	}
	defer client.Close()
	return requestOver(t, client, request)
}

// requestOver sends a request and fails the test on a transport error.
// Call it only from the test goroutine.
func requestOver(t *testing.T, client *ssh.Client, request string) answer {
	t.Helper()
	got, err := sendRequest(client, request)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// sendRequest returns the reply and any transport error so callers can use it
// from a goroutine.
func sendRequest(client *ssh.Client, request string) (answer, error) {
	session, err := client.NewSession()
	if err != nil {
		return answer{}, fmt.Errorf("open a session for %q: %w", request, err)
	}
	defer session.Close()
	var stdout, stderr bytes.Buffer
	session.Stdout, session.Stderr = &stdout, &stderr
	answered := make(chan error, 1)
	go func() { answered <- session.Run(request) }()
	select {
	case err = <-answered:
	case <-time.After(patience):
		return answer{}, fmt.Errorf("request %q: no answer after %v", request, patience)
	}
	got := answer{}
	var exit *ssh.ExitError
	switch {
	case errors.As(err, &exit):
		got.exitStatus = exit.ExitStatus()
	case err != nil:
		return answer{}, fmt.Errorf("request %q: %w", request, err)
	}
	got.stdout, got.stderr = stdout.String(), stderr.String()
	return got, nil
}

// list asks the helper for the state of every service.
func (h *managedHelper) list(t *testing.T) []serviceStatus {
	t.Helper()
	got := h.request(t, "service list")
	if got.exitStatus != 0 {
		t.Fatalf("service list = %v, want exit status 0", got)
	}
	var listed struct {
		Services []serviceStatus `json:"services"`
	}
	decode(t, got.stdout, &listed)
	return listed.Services
}

// status asks the helper for the state of one service.
func (h *managedHelper) status(t *testing.T, name string) serviceStatus {
	t.Helper()
	for _, status := range h.list(t) {
		if status.Name == name {
			return status
		}
	}
	t.Fatalf("service list does not name %q", name)
	return serviceStatus{}
}

// change sends "service start <name>" or "service stop <name>" and returns
// the state of the service that the helper answers with.
func (h *managedHelper) change(t *testing.T, action, name string) serviceStatus {
	t.Helper()
	got := h.request(t, "service "+action+" "+name)
	if got.exitStatus != 0 {
		t.Fatalf("service %s %s = %v, want exit status 0", action, name, got)
	}
	var status serviceStatus
	decode(t, got.stdout, &status)
	return status
}

// waitForState waits until the helper reports the service in the state.
func (h *managedHelper) waitForState(t *testing.T, name, state string) serviceStatus {
	t.Helper()
	var status serviceStatus
	eventually(t, fmt.Sprintf("service %q is %s", name, state), func() bool {
		status = h.status(t, name)
		return status.State == state
	})
	return status
}

// decode reads one JSON value and refuses fields the tests do not know.
func decode(t *testing.T, text string, into any) {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		t.Fatalf("decode %q: %v", text, err)
	}
}

// eventually waits until the condition holds.
func eventually(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(patience)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("waited %v, but not yet: %s", patience, what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// processExists reports whether a process with this ID exists, finished
// but not yet cleaned up included.
func processExists(pid int) bool {
	_, err := os.Stat(fmt.Sprintf("/proc/%d", pid))
	return err == nil
}
