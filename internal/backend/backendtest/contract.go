// Package backendtest holds the contract suite: the rules of the backend
// interface, written as tests that run against any backend.
//
// Every adapter must pass the suite against the real backend it drives.
// That is what makes the commands of prompt-jail behave the same on every
// backend.
//
// The suite reaches a backend through the interface, so it checks what a
// backend does and reports there. It finds a backend that refuses, forgets
// or mixes up what it was asked for, and a declared capability that the
// backend does not honour in what it reports. It also checks the entries,
// file contents and file modes of workstation folders it asked a backend
// to share.
//
// The suite cannot find a backend whose report is wrong: that an agent
// container in fact reaches nothing but its gateway, and cannot write to a
// shared folder that is read-only, is for the security probes to show,
// which look from inside a sandbox (issue #23).
//
// The package imports Go's testing package, so only tests may import it. A
// test in test/e2e fails if the build of the prompt-jail program for Linux
// or for Windows contains it.
package backendtest

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
)

// Run runs the contract suite: one subtest for every rule, named after the
// rule.
//
// The suite calls newBackend once for each rule and passes its subtest's
// *testing.T. newBackend may use it to skip the rule or register a clean-up.
// Every returned backend must have the same [backend.Declaration]. A
// rule fails if its backend declares otherwise.
//
// The backends may share an installation or server. The suite gives each
// sandbox an identifier with a "contract-" prefix and a random part. It
// tries to remove what it created after checking the rule. If Create
// reports ErrExists for a sandbox the rule does not own, the suite leaves
// it alone. Rules run in order, and newBackend must never call t.Parallel.
// The suite skips a capability rule if it does not apply to the backend.
// Run "go test -v" to see the reason.
//
// The suite cannot try every mistake an adapter can make. It tries the
// kinds that the rules name, and for taking one sandbox for another these:
// identifiers of which one is the beginning of the other; identifiers of
// the greatest length that differ in one character only, the last one or
// the first one after "contract-" and the random part, which the
// identifiers of one rule share; and identifiers that differ in a hyphen
// only. An adapter that derives names from an identifier in a way of its
// own tries that way in tests of its own.
//
// Run the suite against a backend that holds nothing of value, with an
// adapter that keeps nothing of value on the workstation. This is what the
// suite asks of them:
//
//   - It creates, starts, stops and deletes sandboxes, at most two at a
//     time.
//   - It calls the operations with identifiers that are not valid, which
//     an adapter that breaks the rules could hand on to its backend or use
//     in the name of a file.
//   - It creates folders named "prompt-jail-contract-" and a random part
//     in the temporary folder of the machine the test runs on, each with
//     one small file in it, and asks the backend to share them. Every
//     backend gets such a request: one that declares shared folders is
//     asked to share them, and one that does not is asked to share one and
//     must refuse. The suite compares directory entries, file content,
//     and the file modes reported by Go for the folder and its file. On
//     Windows the permission bits reflect the read-only attribute.
//     Ownership, access control lists and extended attributes such as
//     security labels are outside this comparison. The suite removes the
//     folders after the check.
//
// The suite gives a backend two minutes to delete the sandboxes of one
// rule. When a backend does not answer within them, the suite says which
// sandboxes may be left, calls that backend no more for the rule, and ends
// without checking the rules that follow: each would leave more behind.
// The suite sets no such limit on the calls of a rule itself. A call that
// never returns runs into the time limit of "go test"; what the rule
// created then stays on the backend, under identifiers that start with
// "contract-".
//
// The test of an adapter runs the suite once, against the backend the
// adapter is for:
//
//	func TestAdapterPassesTheContractSuite(t *testing.T) {
//		backendtest.Run(t, func(t *testing.T) backend.Backend {
//			return newAdapter() // however the adapter is made
//		})
//	}
//
// The fake backend runs it twice, with and without the capability to share
// folders, because it stands for both kinds of backend.
func Run(t *testing.T, newBackend func(t *testing.T) backend.Backend) {
	var (
		// silent is set when a backend did not answer during a clean-up.
		silent atomic.Bool
		// firstDeclaration is the reference for comparing declarations
		// across rules. Each rule uses its own backend's declaration.
		firstDeclaration *backend.Declaration
	)
	for _, r := range rules {
		if silent.Load() {
			t.Fatalf("the rule %q and the rules after it were not checked: the backend did not answer in the clean-up of the rule before", r.says)
		}
		t.Run(r.says, func(t *testing.T) {
			b := newBackend(t)
			declaration := snapshotDeclaration(b)
			if err := declaration.Validate(); err != nil {
				t.Fatal(err)
			}
			switch {
			case firstDeclaration == nil:
				firstDeclaration = &declaration
			case !declaration.Equal(*firstDeclaration):
				t.Fatalf("the backend for this rule declares %s, and the backend for the first rule declared %s, want that newBackend returns backends that declare the same", shown(declaration), shown(*firstDeclaration))
			}
			if !r.appliesTo(declaration) {
				t.Skipf("the rule is for a backend %s; the backend %q is not one", r.appliesToWhich(), declaration.Name)
			}
			// What may be left on the backend fails the rule, also when
			// the backend ended the test from inside an operation, with
			// the t that newBackend was given.
			left := func(err error) {
				if errors.Is(err, errNoAnswer) {
					silent.Store(true)
				}
				t.Error(err)
			}
			if err := r.checkOn(t.Context(), b, declaration, left); err != nil {
				t.Error(err)
			}
		})
	}
}

// snapshotDeclaration copies the declaration so a backend cannot change
// the saved capability list by modifying the one it returned.
func snapshotDeclaration(b backend.Backend) backend.Declaration {
	declaration := b.Declaration()
	declaration.Capabilities = slices.Clone(declaration.Capabilities)
	return declaration
}

// rule is one rule of the contract.
type rule struct {
	// says is the rule as a sentence about a backend.
	says string
	// needs and lacks limit the rule to the backends that have declared, or
	// have not declared, a capability.
	needs, lacks backend.Capability
	// check returns nil when the backend of the scenario keeps the rule, and
	// otherwise an error that says what the backend did instead.
	check func(s *scenario) error
}

// appliesTo reports whether the rule applies to the backend's declaration.
func (r rule) appliesTo(declared backend.Declaration) bool {
	return (r.needs == "" || declared.Has(r.needs)) && (r.lacks == "" || !declared.Has(r.lacks))
}

// appliesToWhich says which backends a rule with needs or lacks is for.
func (r rule) appliesToWhich() string {
	if r.needs != "" {
		return fmt.Sprintf("that declares the capability %q", string(r.needs))
	}
	return fmt.Sprintf("that does not declare the capability %q", string(r.lacks))
}

// checkOn checks the rule on b and returns what the backend did instead of
// keeping it. It then removes what the check created and hands what went
// wrong in that to left: every sandbox that may be left on the backend, and
// every shared folder that the backend did not leave as it was.
//
// The clean-up also runs when the check does not return: when the backend
// panics, and when it ends the test from inside an operation, as t.Skip and
// t.Fatal do. That is why what may be left goes to left and is not
// returned.
func (r rule) checkOn(ctx context.Context, b backend.Backend, declaration backend.Declaration, left func(error)) error {
	// rand.Text returns digits and uppercase letters; an identifier takes
	// no uppercase letters.
	s := &scenario{
		ctx:         ctx,
		backend:     b,
		declaration: declaration,
		run:         strings.ToLower(rand.Text()[:8]),
		created:     map[backend.ID]createdSandbox{},
		names:       map[backend.ID]backend.SandboxName{},
	}
	defer func() {
		if err := s.cleanUp(); err != nil {
			left(err)
		}
	}()
	return r.check(s)
}

// cleanUpTimeout is how long the clean-up of one rule waits for a backend
// to delete the sandboxes of the rule and to say that they are gone. The
// context of these calls ends then, and the clean-up stops waiting, also
// for a backend that does not watch its context. Without a limit, a Delete
// that hangs would run into the time limit of "go test", which ends the
// tests without a word about what is left.
var cleanUpTimeout = 2 * time.Minute

// errNoAnswer is what the clean-up reports for a backend that did not
// answer within cleanUpTimeout.
var errNoAnswer = errors.New("the backend did not answer in time")

// scenario is the work of one rule on one backend.
type scenario struct {
	ctx     context.Context
	backend backend.Backend
	// declaration is the value read from this rule's backend before any
	// check. It guides the requests and assertions made by the rule.
	declaration backend.Declaration
	// run is a random part of every identifier of the scenario, so that the
	// sandboxes of two runs on one backend do not meet.
	run string
	// created records successful Creates. A successful Delete ends the
	// rule's ownership. The record stays in case a later Create collides
	// with a possible remnant.
	created map[backend.ID]createdSandbox
	// Record the expected name before Create, even if it leaves a partial sandbox.
	names map[backend.ID]backend.SandboxName
	// possibleRemnants holds errors for sandboxes the suite reports but
	// leaves alone because another run may own them.
	possibleRemnants []error
	// ids and folders are what cleanUp removes.
	ids     []backend.ID
	folders []madeFolder
}

// createdSandbox holds the expected folders of a successful Create
// and whether Delete has since released its identifier.
type createdSandbox struct {
	folders  []backend.SharedFolder
	released bool
}

// id returns a new identifier for a sandbox of the scenario. Two labels of
// which one is the beginning of the other give two identifiers of that
// kind.
func (s *scenario) id(label string) backend.ID {
	id := s.sandboxID(label)
	s.trackForCleanUp(id)
	return id
}

// sandboxID builds an identifier without scheduling it for clean-up.
func (s *scenario) sandboxID(label string) backend.ID {
	return backend.ID("contract-" + s.run + "-" + label)
}

// trackForCleanUp schedules an identifier for removal after the rule.
func (s *scenario) trackForCleanUp(id backend.ID) {
	s.ids = append(s.ids, id)
}

// skipCleanUpFor removes an identifier from the clean-up list when the
// rule has deleted it or cannot establish ownership.
func (s *scenario) skipCleanUpFor(id backend.ID) {
	s.ids = slices.DeleteFunc(s.ids, func(candidate backend.ID) bool { return candidate == id })
}

// longID returns a new identifier of 40 characters, the most there can be.
// After the beginning that all identifiers of the scenario share, it
// starts with first and ends in last, so that two of them can differ in one
// of the two characters only.
func (s *scenario) longID(first, last byte) backend.ID {
	id := "contract-" + s.run + "-" + string(first)
	id += strings.Repeat("x", 39-len(id)) + string(last)
	s.trackForCleanUp(backend.ID(id))
	return backend.ID(id)
}

// cleanUp removes the sandboxes and folders still on its list, even if the
// test was cancelled. It reports possible remnants from the rule and any
// sandbox the clean-up could not delete or verify as gone. If a call does
// not answer within cleanUpTimeout, cleanUp stops calling the backend and
// names the sandboxes it did not try.
//
// After trying to delete the sandboxes, cleanUp reports any change to a
// prepared folder's entries, file contents or modes. It also reports
// failures to remove a folder.
//
// ids holds valid identifiers, with one exception: an identifier that is
// not valid and under which Create reported success all the same. So
// cleanUp deletes under an identifier that is not valid only where a
// backend has a sandbox under it. The suite removes an identifier from
// ids when Delete succeeds or Create returns ErrExists for a sandbox
// the rule does not own.
func (s *scenario) cleanUp() error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), cleanUpTimeout)
	defer cancel()
	left := s.possibleRemnants
	answers := true
	for _, id := range s.ids {
		if !answers || ctx.Err() != nil {
			left = append(left, fmt.Errorf("the sandbox %q may be left on the backend: the clean-up did not try to delete it: %w", string(id), errNoAnswer))
			continue
		}
		err := s.removeAndLook(ctx, id)
		if errors.Is(err, errNoAnswer) {
			answers = false
		}
		if err != nil {
			left = append(left, fmt.Errorf("the sandbox %q may be left on the backend: %w", string(id), err))
		}
	}
	if err := s.foldersAsMade("after the clean-up"); err != nil {
		left = append(left, err)
	}
	for _, folder := range s.folders {
		if err := os.RemoveAll(folder.path); err != nil {
			left = append(left, err)
		}
	}
	return errors.Join(left...)
}

// removeAndLook deletes the sandbox with the identifier, if there is one,
// and returns nil when the backend then says that it has none.
//
// Whatever the backend does, removeAndLook returns: a backend that panics
// or that ends the test from inside the call gives an error, and one that
// does not answer before ctx ends gives errNoAnswer. The calls therefore
// run in a goroutine of their own, which a backend that never answers
// keeps.
func (s *scenario) removeAndLook(ctx context.Context, id backend.ID) error {
	timedOut := fmt.Errorf("%w, within %s for the sandboxes of one rule", errNoAnswer, cleanUpTimeout)
	answer := make(chan error, 1)
	go func() {
		// What stands when the calls below do not return.
		err := errors.New("the backend ended the test from inside the call")
		defer func() {
			if cause := recover(); cause != nil {
				err = fmt.Errorf("the backend panicked: %q", fmt.Sprint(cause))
			}
			answer <- err
		}()
		if ctx.Err() != nil {
			err = timedOut
			return
		}
		if deleteErr := s.deleteEverything(ctx, id); deleteErr != nil && !errors.Is(deleteErr, backend.ErrNotFound) {
			err = failed("Delete", deleteErr)
			return
		}
		// Deleted, gone already or never created: the backend must agree
		// with itself.
		if ctx.Err() != nil {
			err = timedOut
			return
		}
		_, statusErr := s.backend.Status(ctx, id)
		err = expectError(statusErr, backend.ErrNotFound, "ErrNotFound", "Status after Delete")
	}()
	select {
	case err := <-answer:
		if ctx.Err() != nil {
			return timedOut
		}
		return err
	case <-ctx.Done():
		return timedOut
	}
}

// The suite puts one file into every folder it shares, so that it can tell
// whether a backend left the folder as it was.
const (
	keptFile    = "kept-by-the-contract-suite"
	keptContent = "A backend leaves this folder and this file as they are.\n"
)

// madeFolder records a folder the suite created and the original modes
// of the folder and its file.
type madeFolder struct {
	path                 string
	folderMode, fileMode fs.FileMode
	prepared             bool // both original modes are recorded
}

// folder returns a new folder on the workstation to share, with keptFile
// in it.
func (s *scenario) folder() (string, error) {
	path, err := os.MkdirTemp("", "prompt-jail-contract-")
	if err != nil {
		return "", fmt.Errorf("create a folder to share: %w", err)
	}
	// Known to cleanUp from here on, whatever fails below.
	s.folders = append(s.folders, madeFolder{path: path})
	made := &s.folders[len(s.folders)-1]
	file := filepath.Join(path, keptFile)
	if err := os.WriteFile(file, []byte(keptContent), 0o600); err != nil {
		return "", fmt.Errorf("create a file in the folder to share: %w", err)
	}
	if made.folderMode, err = fileMode(path); err != nil {
		return "", err
	}
	if made.fileMode, err = fileMode(file); err != nil {
		return "", err
	}
	made.prepared = true
	return path, nil
}

// fileMode reads a path's mode without following a symbolic link.
func fileMode(path string) (fs.FileMode, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	return info.Mode(), nil
}

// asMade returns nil if the folder contains only the original file name,
// with the same contents and the same modes for the file and folder. It
// checks the modes first so it can reject replacement symbolic links
// before reading any directory entries or file contents.
func (f madeFolder) asMade() error {
	file := filepath.Join(f.path, keptFile)
	for _, item := range []struct {
		path, kind string
		was        fs.FileMode
	}{{f.path, "a directory", f.folderMode}, {file, "a regular file", f.fileMode}} {
		now, err := fileMode(item.path)
		if err != nil {
			return err
		}
		if now.Type() != item.was.Type() {
			if now&fs.ModeSymlink != 0 {
				return fmt.Errorf("%q is a symbolic link, want %s", item.path, item.kind)
			}
			return fmt.Errorf("%q changed type, want %s", item.path, item.kind)
		}
		if now != item.was {
			return fmt.Errorf("the mode of %q changed from %v to %v", item.path, item.was, now)
		}
	}

	entries, err := os.ReadDir(f.path)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() != keptFile {
			return fmt.Errorf("it holds %q, which the suite did not put there", entry.Name())
		}
	}
	content, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	if string(content) != keptContent {
		return fmt.Errorf("the content of its file %q changed", keptFile)
	}
	return nil
}

// foldersAsMade returns an error for every folder of the scenario that is
// not as the suite made it. when says after which step, for the error.
func (s *scenario) foldersAsMade(when string) error {
	var changed []error
	for _, folder := range s.folders {
		if !folder.prepared {
			continue
		}
		if err := folder.asMade(); err != nil {
			changed = append(changed, fmt.Errorf("%s: the folder %q is not as the suite made it: %w; a backend leaves a folder on the workstation as it is", when, folder.path, err))
		}
	}
	return errors.Join(changed...)
}

// folderIfShared returns one writable shared folder for a backend that
// declares shared folders, and none for a backend that does not. A rule for
// every backend uses it to give one of its sandboxes all that a sandbox of
// the backend can have.
func (s *scenario) folderIfShared() ([]backend.SharedFolder, error) {
	if !s.declaration.Has(backend.CanShareFolders) {
		return nil, nil
	}
	folder, err := s.folder()
	if err != nil {
		return nil, err
	}
	return []backend.SharedFolder{{WorkstationPath: folder, AgentContainerPath: "/workspace", Writable: true}}, nil
}

// request returns the request for a sandbox of the scenario. Every rule
// builds its requests here, so that what a later issue adds to a request
// is added in one place.
func (s *scenario) request(id backend.ID, folders ...backend.SharedFolder) backend.SandboxRequest {
	return backend.SandboxRequest{ID: id, Name: scenarioName(id), SharedFolders: folders}
}

func scenarioName(id backend.ID) backend.SandboxName {
	name := backend.SandboxName("sandbox-" + strings.TrimPrefix(string(id), "contract-"))
	if name.Validate() != nil {
		// Rules that submit invalid identifiers still use a valid name.
		name = "contract-sandbox"
	}
	return name
}

// failed returns the error for a call that returned err where it had to
// succeed. It quotes the text of err: an adapter may hand on what its
// backend printed, with characters that a terminal obeys.
func failed(call string, err error) error {
	return fmt.Errorf("%s returns the error %q", call, err)
}

// create calls Create with the rule's active context and reports errors.
func (s *scenario) create(id backend.ID, folders ...backend.SharedFolder) error {
	if err := s.createWithContext(s.ctx, s.request(id, folders...)); err != nil {
		if errors.Is(err, backend.ErrExists) && !slices.Contains(s.ids, id) {
			return fmt.Errorf("%v. The suite leaves sandbox %q alone because another run may own it.", failed("Create", err), string(id))
		}
		return failed("Create", err)
	}
	return nil
}

// createWithContext calls Create and records each sandbox it creates.
// It schedules clean-up before reusing a released identifier in case
// Create leaves a partial sandbox. An ErrExists on an identifier the
// rule does not own excludes it from clean-up. After reuse, that error
// also records a possible remnant for the clean-up report.
func (s *scenario) createWithContext(ctx context.Context, request backend.SandboxRequest) error {
	// Keep the expectation even if the backend rewrites the request slice.
	expected := slices.Clone(request.SharedFolders)
	previous, wasCreated := s.created[request.ID]
	if !wasCreated || previous.released {
		s.names[request.ID] = request.EffectiveName()
	}
	if previous.released {
		// Record a new attempt before Create in case it leaves a part.
		s.trackForCleanUp(request.ID)
	}
	err := s.backend.Create(ctx, request)
	switch {
	case err == nil:
		s.created[request.ID] = createdSandbox{folders: expected}
	case errors.Is(err, backend.ErrExists):
		if !wasCreated || previous.released {
			s.skipCleanUpFor(request.ID)
			if wasCreated {
				s.possibleRemnants = append(s.possibleRemnants, fmt.Errorf("the sandbox %q may be left on the backend: Create returned ErrExists after Delete succeeded. The clean-up did not try to delete it because another run may own it", string(request.ID)))
			}
		}
	}
	return err
}

func (s *scenario) start(id backend.ID) error {
	if err := s.backend.Start(s.ctx, id, s.names[id]); err != nil {
		return failed("Start", err)
	}
	return nil
}

func (s *scenario) stop(id backend.ID) error {
	if err := s.backend.Stop(s.ctx, id, s.names[id]); err != nil {
		return failed("Stop", err)
	}
	return nil
}

// The suite removes its temporary sandboxes and their volumes.
func (s *scenario) deleteEverything(ctx context.Context, id backend.ID) error {
	name := s.names[id]
	if name == "" {
		name = scenarioName(id)
	}
	return s.backend.Delete(ctx, id, name, backend.DeleteOptions{RemoveVolumes: true})
}

const deleteEverythingRule = "Delete with RemoveVolumes removes a sandbox even while it runs, preserves shared folders, and frees the identifier for a sandbox with fresh storage"

// remove calls Delete and verifies absence with Status. A successful
// Delete releases the identifier from clean-up. If Status cannot confirm
// absence, the suite reports a possible remnant without deleting again.
func (s *scenario) remove(id backend.ID) error {
	if err := s.deleteEverything(s.ctx, id); err != nil {
		return failed("Delete", err)
	}
	s.skipCleanUpFor(id)
	if previous, wasCreated := s.created[id]; wasCreated {
		previous.released = true
		s.created[id] = previous
	}
	confirmed := false
	// Status may panic or end the test instead of confirming the Delete.
	defer func() {
		if !confirmed {
			s.possibleRemnants = append(s.possibleRemnants, fmt.Errorf("the sandbox %q may be left on the backend: Status did not confirm its absence after Delete", string(id)))
		}
	}()
	err := s.expectGone(id, "after Delete")
	confirmed = err == nil
	return err
}

// expect returns an error unless the backend reports the sandbox the way
// the scenario left it: that it runs, or does not run, as running says;
// with the one network the interface asks for; and with the shared folders
// of its request, in any order, and no other. when says after which step;
// the error names the step and the sandbox.
//
// Every look at a sandbox also checks its name and identifier labels.
func (s *scenario) expect(id backend.ID, running bool, when string) error {
	where := fmt.Sprintf("%s, sandbox %q", when, string(id))
	status, err := s.backend.Status(s.ctx, id)
	if err != nil {
		return fmt.Errorf("%s: %w", where, failed("Status", err))
	}
	if want := s.names[id]; status.Name != want || status.ID != id {
		return fmt.Errorf("%s: the backend reports name %q and identifier %q, want %q and %q", where, status.Name, status.ID, want, id)
	}
	if status.Running != running {
		return fmt.Errorf("%s: the sandbox %s, want that it %s", where, runs(status.Running), runs(running))
	}
	if err := status.Network.Check(); err != nil {
		return fmt.Errorf("%s: %w", where, err)
	}
	if want := s.created[id].folders; !slices.Equal(sortedByPath(status.SharedFolders), sortedByPath(want)) {
		return fmt.Errorf("%s: the sandbox has the shared folders %s, want %s", where, shown(status.SharedFolders), shown(want))
	}
	return nil
}

// expectBoth is expect for two sandboxes, which both run or both do not.
func (s *scenario) expectBoth(one, other backend.ID, running bool, when string) error {
	return steps(
		func() error { return s.expect(one, running, when) },
		func() error { return s.expect(other, running, when) },
	)
}

func runs(running bool) string {
	if running {
		return "runs"
	}
	return "does not run"
}

// expectGone returns an error unless Status reports the sandbox gone.
func (s *scenario) expectGone(id backend.ID, when string) error {
	_, err := s.backend.Status(s.ctx, id)
	return expectError(err, backend.ErrNotFound, "ErrNotFound", fmt.Sprintf("Status %s, sandbox %q", when, string(id)))
}

// sortedByPath returns the folders in the order of their paths in the agent
// container.
func sortedByPath(folders []backend.SharedFolder) []backend.SharedFolder {
	return slices.SortedFunc(slices.Values(folders), func(a, b backend.SharedFolder) int {
		return strings.Compare(a.AgentContainerPath, b.AgentContainerPath)
	})
}

// shown returns a value that a backend reported in Go's notation, quoted:
// what a backend reports may hold characters that a terminal obeys.
func shown(reported any) string {
	return strconv.Quote(fmt.Sprintf("%+v", reported))
}

// expectError returns an error unless err wraps want, which is called name.
// call says which call returned err, for the error.
func expectError(err, want error, name, call string) error {
	switch {
	case errors.Is(err, want):
		return nil
	case err == nil:
		return fmt.Errorf("%s returns no error, want one that wraps %s", call, name)
	}
	return fmt.Errorf("%s returns the error %q, want one that wraps %s", call, err, name)
}

// steps runs the steps in order and returns the first error.
func steps(steps ...func() error) error {
	for _, step := range steps {
		if err := step(); err != nil {
			return err
		}
	}
	return nil
}

// invalidIDs are identifiers that are not valid, each for a different reason:
// see backend.ID. Among them are the ones that a command line, a shell, a
// path or a mount option could misread.
//
// The first ones do no harm where an adapter hands them on: they are the
// name of nothing. An operation that does not check an identifier at all is
// caught with one of them, before it sees the empty identifier or one that
// stands for many names.
var invalidIDs = []backend.ID{
	"Contract",
	"contract_sandbox",
	"contract sandbox",
	"contract.sandbox",
	"-contract",
	"contract-",
	"--help",
	"",
	"contract/sandbox",
	"../contract",
	`contract\sandbox`,
	"contract:sandbox",
	"contract,sandbox",
	"contract;sandbox",
	"contract=sandbox",
	"contract@sandbox",
	"contract%sandbox",
	"contract*",
	"contract|sandbox",
	"contract&sandbox",
	"$(contract)",
	"`contract`",
	"'contract'",
	`"contract"`,
	"contract\n",
	"contract\r",
	"contract\tsandbox",
	"contract\x00",
	"cöntract",
	"contract-٣", // a digit that is not one of 0 to 9
	backend.ID(strings.Repeat("c", 41)),
}

// rules are the rules of the contract. A new rule needs a backend that
// breaks it among the deviations in the tests of this package; a test fails
// without one.
var rules = []rule{
	// The declaration decides which requests are refused and which rules of
	// this suite a backend is held to, so it must not change with what the
	// backend is asked to do.
	{says: "the declaration is valid and never changes", check: func(s *scenario) error {
		declared := s.declaration
		if err := declared.Validate(); err != nil {
			return err
		}
		unchanged := func(when string) func() error {
			return func() error {
				if now := s.backend.Declaration(); !now.Equal(declared) {
					return fmt.Errorf("the backend declares %s at first and %s %s, want the same", shown(declared), shown(now), when)
				}
				return nil
			}
		}
		id := s.id("a")
		return steps(
			unchanged("on the second call"),
			func() error { return s.create(id) },
			unchanged("after Create"),
			func() error { return s.start(id) },
			unchanged("after Start"),
			func() error { return s.stop(id) },
			unchanged("after Stop"),
			func() error { return s.remove(id) },
			unchanged("after Delete"),
		)
	}},
	{says: "a created sandbox exists and does not run", check: func(s *scenario) error {
		id := s.id("a")
		return steps(
			func() error { return s.create(id) },
			func() error { return s.expect(id, false, "after Create") },
		)
	}},
	{says: "Start makes a sandbox run, Stop stops it, and it can be started again", check: func(s *scenario) error {
		id := s.id("a")
		return steps(
			func() error { return s.create(id) },
			func() error { return s.start(id) },
			func() error { return s.expect(id, true, "after Start") },
			func() error { return s.stop(id) },
			func() error { return s.expect(id, false, "after Stop") },
			func() error { return s.start(id) },
			func() error { return s.expect(id, true, "after Stop and a second Start") },
		)
	}},
	{says: "Status reports each sandbox's name and identifier", check: func(s *scenario) error {
		named, sameName, unnamed := s.id("named"), s.id("same-name"), s.id("unnamed")
		name := s.request(named).Name
		create := func(id backend.ID, name backend.SandboxName) func() error {
			return func() error {
				if err := s.createWithContext(s.ctx, backend.SandboxRequest{ID: id, Name: name}); err != nil {
					return failed("Create", err)
				}
				return nil
			}
		}
		return steps(
			create(named, name),
			create(sameName, name),
			create(unnamed, ""),
			func() error { return s.expectBoth(named, sameName, false, "after Create with the same name") },
			func() error { return s.expect(unnamed, false, "after Create with an empty name") },
		)
	}},
	{says: "Start of a running sandbox and Stop of a stopped sandbox succeed and change nothing", check: func(s *scenario) error {
		id := s.id("a")
		return steps(
			func() error { return s.create(id) },
			func() error { return s.stop(id) },
			func() error { return s.expect(id, false, "after Stop of a stopped sandbox") },
			func() error { return s.start(id) },
			func() error { return s.start(id) },
			func() error { return s.expect(id, true, "after Start of a running sandbox") },
		)
	}},
	// A backend that keeps a part of a deleted sandbox and gives it to the
	// next one under the identifier would hand on what the old one had. So
	// the sandbox that is deleted here runs and, where the backend can
	// share folders, has one; the new one must have neither, also when it
	// is started. The other sandbox is created while the one with the
	// folder exists, and must not get the folder either. The folder itself
	// is the user's: it must be on the workstation as it was.
	{says: deleteEverythingRule, check: func(s *scenario) error {
		shared, err := s.folderIfShared()
		if err != nil {
			return err
		}
		stopped, running := s.id("stopped"), s.id("running")
		return steps(
			func() error { return s.create(running, shared...) },
			func() error { return s.create(stopped) },
			func() error { return s.expect(stopped, false, "after Create beside another sandbox") },
			func() error { return s.expect(running, false, "after Create of another sandbox") },
			func() error { return s.remove(stopped) },
			func() error { return s.start(running) },
			func() error { return s.remove(running) },
			func() error { return s.foldersAsMade("after Delete of a running sandbox") },
			func() error { return s.create(running) },
			func() error {
				return s.expect(running, false, "after Create with the identifier of a deleted sandbox")
			},
			func() error { return s.start(running) },
			func() error {
				return s.expect(running, true, "after Start of a sandbox with the identifier of a deleted one")
			},
		)
	}},
	{says: "Start and Stop refuse a different sandbox name without changing the sandbox", check: func(s *scenario) error {
		id := s.id("guard")
		return steps(
			func() error { return s.create(id) },
			func() error {
				return expectError(s.backend.Start(s.ctx, id, "another-name"), backend.ErrIdentityMismatch, "ErrIdentityMismatch", "Start with the wrong name")
			},
			func() error { return s.expect(id, false, "after refusing Start") },
			func() error { return s.start(id) },
			func() error {
				return expectError(s.backend.Stop(s.ctx, id, "another-name"), backend.ErrIdentityMismatch, "ErrIdentityMismatch", "Stop with the wrong name")
			},
			func() error { return s.expect(id, true, "after refusing Stop") },
		)
	}},
	{says: "Delete keeps volumes by default, and removing them frees the identifier", check: func(s *scenario) error {
		id := s.id("kept-volumes")
		refuseWrongName := func(target string) error {
			for _, name := range []backend.SandboxName{"another-name", ""} {
				err := s.backend.Delete(s.ctx, id, name, backend.DeleteOptions{RemoveVolumes: true})
				if failure := expectError(err, backend.ErrIdentityMismatch, "ErrIdentityMismatch", "Delete "+target+" with the wrong or missing name"); failure != nil {
					return failure
				}
			}
			return nil
		}
		return steps(
			func() error { return s.create(id) },
			func() error { return refuseWrongName("a sandbox") },
			func() error {
				if err := s.backend.Delete(s.ctx, id, s.names[id], backend.DeleteOptions{}); err != nil {
					return failed("Delete without removing volumes", err)
				}
				return s.expectGone(id, "after Delete without removing volumes")
			},
			func() error { return refuseWrongName("retained volumes") },
			func() error {
				err := s.backend.Delete(s.ctx, id, "another-name", backend.DeleteOptions{})
				return expectError(err, backend.ErrIdentityMismatch, "ErrIdentityMismatch", "Retry Delete with the wrong name on retained volumes")
			},
			func() error {
				err := s.createWithContext(s.ctx, s.request(id))
				return expectError(err, backend.ErrExists, "ErrExists", "Create with retained volumes")
			},
			func() error {
				if err := s.backend.Delete(s.ctx, id, s.names[id], backend.DeleteOptions{}); err != nil {
					return failed("Retry Delete with retained volumes", err)
				}
				return nil
			},
			func() error { return s.remove(id) },
			func() error {
				err := s.deleteEverything(s.ctx, id)
				return expectError(err, backend.ErrNotFound, "ErrNotFound", "Delete after removing retained volumes")
			},
			func() error { return s.create(id) },
		)
	}},
	{says: "Start, Stop, Delete and Status fail with ErrNotFound for a sandbox the backend does not have", check: func(s *scenario) error {
		id := s.sandboxID("missing")
		_, statusErr := s.backend.Status(s.ctx, id)
		if statusErr == nil {
			return fmt.Errorf("sandbox %q already exists before the missing-sandbox probe. The suite leaves it alone", string(id))
		}
		if err := expectError(statusErr, backend.ErrNotFound, "ErrNotFound", fmt.Sprintf("Status before the missing-sandbox probe, sandbox %q", string(id))); err != nil {
			return err
		}
		// A broken lifecycle call might create a sandbox at this identifier.
		s.trackForCleanUp(id)
		missing := func(call string, err error) error {
			return expectError(err, backend.ErrNotFound, "ErrNotFound", call+" for a sandbox the backend does not have")
		}
		return steps(
			func() error { return missing("Start", s.backend.Start(s.ctx, id, scenarioName(id))) },
			func() error { return missing("Stop", s.backend.Stop(s.ctx, id, scenarioName(id))) },
			func() error {
				return missing("Delete without volumes", s.backend.Delete(s.ctx, id, scenarioName(id), backend.DeleteOptions{}))
			},
			func() error { return missing("Delete", s.deleteEverything(s.ctx, id)) },
			func() error {
				_, err := s.backend.Status(s.ctx, id)
				return missing("Status", err)
			},
		)
	}},
	// The refused request differs from the one the sandbox was created
	// with where the backend allows a difference: it asks for a writable
	// shared folder. A backend that refuses and applies the request all the
	// same would open a folder to a running sandbox.
	{says: "Create fails with ErrExists for an identifier that is taken, and leaves the sandbox that has it as it is", check: func(s *scenario) error {
		differs, err := s.folderIfShared()
		if err != nil {
			return err
		}
		id := s.id("a")
		return steps(
			func() error { return s.create(id) },
			func() error { return s.start(id) },
			func() error {
				err := s.createWithContext(s.ctx, s.request(id, differs...))
				return expectError(err, backend.ErrExists, "ErrExists", "Create with an identifier that is taken")
			},
			func() error { return s.expect(id, true, "after the refused Create") },
		)
	}},
	// An adapter finds the things of a sandbox on its backend by names it
	// built from the identifier. One that looks for a name by its beginning,
	// cuts a name to a length at either end, or drops a character takes one
	// sandbox for another. So the two sandboxes of each pair here have
	// identifiers of that kind: the first is the beginning of the second;
	// two of the greatest length differ in their last character only, and
	// two in the first one after the beginning that all identifiers of
	// the scenario share; and two differ in a hyphen only.
	{says: "an operation on one sandbox leaves every other sandbox as it is, also one whose identifier is much the same", check: func(s *scenario) error {
		for _, pair := range [][2]backend.ID{
			{s.id("one"), s.id("one-2")},
			{s.longID('x', 'a'), s.longID('x', 'b')},
			{s.longID('a', 'x'), s.longID('b', 'x')},
			{s.id("ab"), s.id("a-b")},
		} {
			one, other := pair[0], pair[1]
			if err := steps(
				func() error { return s.create(one) },
				func() error { return s.create(other) },
				func() error { return s.expect(one, false, "after Create of another sandbox") },
				func() error { return s.start(one) },
				func() error { return s.expect(other, false, "after Start of another sandbox") },
				func() error { return s.start(other) },
				func() error { return s.stop(one) },
				func() error { return s.expect(other, true, "after Stop of another sandbox") },
				func() error { return s.stop(other) },
				func() error { return s.start(one) },
				func() error { return s.expect(other, false, "after a second Start of another sandbox") },
				func() error { return s.remove(one) },
				func() error { return s.expect(other, false, "after Delete of another sandbox") },
				func() error { return s.remove(other) },
			); err != nil {
				return fmt.Errorf("with the identifiers %q and %q: %w", string(one), string(other), err)
			}
		}
		return nil
	}},
	{says: "every operation fails with ErrInvalidID for an identifier that is not valid, and Create accepts one of 40 characters", check: func(s *scenario) error {
		for _, id := range invalidIDs {
			invalid := func(call string, err error) error {
				return expectError(err, backend.ErrInvalidID, "ErrInvalidID", fmt.Sprintf("%s with the identifier %q", call, string(id)))
			}
			// The check asks Status first, which changes nothing, and
			// Delete last. It stops at the first operation that does not
			// refuse the identifier and calls nothing more with it. Only
			// when Create reported success does cleanUp get the identifier:
			// the backend then has a sandbox that must not stay.
			if err := steps(
				func() error {
					_, err := s.backend.Status(s.ctx, id)
					return invalid("Status", err)
				},
				func() error {
					err := s.createWithContext(s.ctx, s.request(id))
					switch {
					case err == nil:
						s.trackForCleanUp(id)
					case !errors.Is(err, backend.ErrInvalidID):
						// The backend went on to something that failed.
						return fmt.Errorf("%w; if the backend created something under the identifier, it is left there: the clean-up of the suite deletes under an identifier that is not valid only when Create reported success", invalid("Create", err))
					}
					return invalid("Create", err)
				},
				func() error { return invalid("Start", s.backend.Start(s.ctx, id, scenarioName(id))) },
				func() error { return invalid("Stop", s.backend.Stop(s.ctx, id, scenarioName(id))) },
				func() error { return invalid("Delete", s.deleteEverything(s.ctx, id)) },
			); err != nil {
				return err
			}
		}
		longest := s.longID('x', 'x')
		return steps(
			func() error { return s.create(longest) },
			func() error { return s.expect(longest, false, "after Create with an identifier of 40 characters") },
		)
	}},
	// A context is done when it was cancelled and when its deadline has
	// passed, and its error says which. An adapter that asks for one of the
	// two only would reach its backend with the other.
	{says: "an operation whose context is done, cancelled or past its deadline fails with the error of the context and changes nothing", check: func(s *scenario) error {
		cancelled, cancel := context.WithCancel(s.ctx)
		cancel()
		expired, release := context.WithDeadline(s.ctx, time.Unix(0, 0))
		defer release()
		for _, done := range []struct {
			ctx     context.Context
			err     error
			errName string
			with    string
			label   string
		}{
			{cancelled, context.Canceled, "context.Canceled", "with a cancelled context", "cancelled"},
			{expired, context.DeadlineExceeded, "context.DeadlineExceeded", "with a context past its deadline", "expired"},
		} {
			refused := func(call string, err error) error {
				return expectError(err, done.err, done.errName, call+" "+done.with)
			}
			id, never := s.id(done.label), s.id("never-"+done.label)
			if err := steps(
				func() error { return s.create(id) },
				func() error { return refused("Create", s.createWithContext(done.ctx, s.request(never))) },
				func() error { return s.expectGone(never, "after Create "+done.with) },
				func() error { return refused("Start", s.backend.Start(done.ctx, id, scenarioName(id))) },
				func() error { return s.expect(id, false, "after Start "+done.with) },
				func() error { return s.start(id) },
				func() error { return refused("Stop", s.backend.Stop(done.ctx, id, scenarioName(id))) },
				func() error { return s.expect(id, true, "after Stop "+done.with) },
				func() error { return refused("Delete", s.deleteEverything(done.ctx, id)) },
				func() error { return s.expect(id, true, "after Delete "+done.with) },
				func() error {
					_, err := s.backend.Status(done.ctx, id)
					return refused("Status", err)
				},
				func() error { return s.expect(id, true, "after Status "+done.with) },
				func() error { return s.remove(id) },
			); err != nil {
				return err
			}
		}
		return nil
	}},
	// Every look at a sandbox checks its network; see expect. This rule
	// looks at two sandboxes at once: a backend that puts every sandbox on
	// one internal network has nothing foreign to report while there is one
	// sandbox only. At its end it deletes one of the two and creates a
	// third: a backend that gives the new sandbox the network of one that
	// is still there, as one that counts its sandboxes would, is found
	// then.
	{says: "the backend reports for each of two sandboxes that the agent container's only network peer is its gateway, and that the gateway is also on an outbound network", check: func(s *scenario) error {
		one, other, third := s.id("a"), s.id("b"), s.id("c")
		both := func(oneRuns, otherRuns bool, when string) func() error {
			return func() error {
				return steps(
					func() error { return s.expect(one, oneRuns, when) },
					func() error { return s.expect(other, otherRuns, when) },
				)
			}
		}
		return steps(
			func() error { return s.create(one) },
			func() error { return s.create(other) },
			both(false, false, "after Create of two sandboxes"),
			func() error { return s.start(one) },
			both(true, false, "after Start of the first sandbox"),
			func() error { return s.start(other) },
			both(true, true, "after Start of both sandboxes"),
			func() error { return s.stop(one) },
			both(false, true, "after Stop of the first sandbox"),
			func() error { return s.start(one) },
			both(true, true, "after Stop and a second Start of the first sandbox"),
			func() error { return s.remove(one) },
			func() error { return s.create(third) },
			func() error { return s.expect(other, true, "after Delete of the first sandbox and Create of a third") },
			func() error { return s.expect(third, false, "after Delete of the first sandbox and Create of a third") },
		)
	}},
	{
		says:  "a backend that declares shared folders creates a sandbox with them and reports each as asked, read-only unless marked writable, and no folder for a sandbox without them",
		needs: backend.CanShareFolders,
		check: func(s *scenario) error {
			var folders [4]string
			for i := range folders {
				folder, err := s.folder()
				if err != nil {
					return err
				}
				folders[i] = folder
			}
			// The sandbox without folders is there first, so that a backend
			// which gives it the folders of the next one is found. An
			// adapter may set the folders up again at every start, so the
			// sandboxes are looked at in every state and after a restart.
			//
			// Then a second sandbox with folders takes the place of the one
			// without. It shares other folders under the same paths, the
			// writable one where the first has the read-only one: a backend
			// that mixes up the folders of two sandboxes is found then.
			plain, shares, alsoShares := s.id("plain"), s.id("shares"), s.id("also-shares")
			// Check the workstation after each lifecycle operation, before
			// a later operation could restore a changed folder or file.
			checkFolders := func(when string, id backend.ID, err error) error {
				if err != nil {
					return err
				}
				return s.foldersAsMade(fmt.Sprintf("%s, sandbox %q", when, string(id)))
			}
			// inEveryState looks at two stopped sandboxes, starts them,
			// stops them and starts them again, and looks after each step.
			// pass says which of the two passes it is, for the error.
			inEveryState := func(one, other backend.ID, pass string) error {
				startBoth := func(when string) func() error {
					return func() error {
						return steps(
							func() error { return checkFolders(pass+", "+when, one, s.start(one)) },
							func() error { return checkFolders(pass+", "+when, other, s.start(other)) },
						)
					}
				}
				return steps(
					func() error { return s.expectBoth(one, other, false, pass+", before the first Start") },
					startBoth("after the first Start"),
					func() error { return s.expectBoth(one, other, true, pass+", after Start") },
					func() error { return checkFolders(pass+", after Stop", one, s.stop(one)) },
					func() error { return s.expect(one, false, pass+", after the first Stop") },
					func() error { return s.expect(other, true, pass+", after the first Stop") },
					func() error { return checkFolders(pass+", after Stop", other, s.stop(other)) },
					func() error { return s.expectBoth(one, other, false, pass+", after Stop") },
					startBoth("after the second Start"),
					func() error { return s.expectBoth(one, other, true, pass+", after Stop and a second Start") },
				)
			}
			const readOnlyPath, writablePath = "/mnt/contract", "/workspace"
			return steps(
				func() error { return checkFolders("after Create without shared folders", plain, s.create(plain)) },
				func() error {
					return checkFolders("after Create with shared folders", shares, s.create(shares,
						backend.SharedFolder{WorkstationPath: folders[0], AgentContainerPath: readOnlyPath},
						backend.SharedFolder{WorkstationPath: folders[1], AgentContainerPath: writablePath, Writable: true},
					))
				},
				func() error { return inEveryState(plain, shares, "with one sandbox that shares folders") },
				func() error {
					return checkFolders("after Delete without shared folders", plain, s.remove(plain))
				},
				func() error {
					return checkFolders("after Create of a second sandbox with shared folders", alsoShares, s.create(alsoShares,
						backend.SharedFolder{WorkstationPath: folders[2], AgentContainerPath: writablePath},
						backend.SharedFolder{WorkstationPath: folders[3], AgentContainerPath: readOnlyPath, Writable: true},
					))
				},
				func() error {
					return checkFolders("before the pass with two shared sandboxes, after Stop", shares, s.stop(shares))
				},
				func() error { return inEveryState(shares, alsoShares, "with two sandboxes that share folders") },
			)
		},
	},
	{
		says:  "a backend that does not declare shared folders fails with a MissingCapabilityError for a request with a shared folder, and creates nothing",
		lacks: backend.CanShareFolders,
		check: func(s *scenario) error {
			folder, err := s.folder()
			if err != nil {
				return err
			}
			id := s.id("a")
			err = s.createWithContext(s.ctx, s.request(id, backend.SharedFolder{WorkstationPath: folder, AgentContainerPath: "/workspace"}))
			var missing *backend.MissingCapabilityError
			switch {
			case err == nil:
				return errors.New("Create with a shared folder returns no error, want a *MissingCapabilityError")
			case !errors.As(err, &missing):
				return fmt.Errorf("Create with a shared folder returns the error %q, want a *MissingCapabilityError", err)
			case missing == nil:
				return errors.New("Create with a shared folder returns a nil *MissingCapabilityError")
			}
			if want := (backend.MissingCapabilityError{Backend: s.declaration.Name, Capability: backend.CanShareFolders}); *missing != want {
				return fmt.Errorf("Create with a shared folder is refused with %s, want %s", shown(*missing), shown(want))
			}
			return s.expectGone(id, "after the refused Create")
		},
	},
}
