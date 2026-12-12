package sandbox

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
)

// Adapters records the locally declared bindings when the command tree is
// built. An invalid binding affects only sandboxes on that backend.
type Adapters struct {
	byName map[string]adapterRegistration
}

// adapterFailure carries the same cause through listings, previews and
// changes, including when a second error blocks the operation.
type adapterFailure struct {
	problem AdapterProblem
	message string
}

func (e adapterFailure) Error() string { return e.message }

// AdapterProblemOf identifies an adapter failure, or returns the empty string.
func AdapterProblemOf(err error) AdapterProblem {
	failure, _ := errors.AsType[adapterFailure](err)
	return failure.problem
}

type adapterRegistration struct {
	backend backend.Backend
	invalid error
}

// Register checks every declaration, including those without an adapter
// on this operating system. Each name must occur once, and any adapter must
// match the complete declaration. Register all backends before first use.
func (a *Adapters) Register(declared backend.Declaration, b backend.Backend) {
	name := declared.Name
	if a.byName == nil {
		a.byName = make(map[string]adapterRegistration)
	}
	_, duplicate := a.byName[name]
	if duplicate || declared.Validate() != nil || !matchesDeclaration(declared, b) {
		a.byName[name] = adapterRegistration{invalid: adapterFailure{
			problem: InvalidRegistration,
			message: fmt.Sprintf("invalid adapter registration for backend %q. %s", name, correctedBuildClause),
		}}
		return
	}
	a.byName[name] = adapterRegistration{backend: b}
}

// RegistrationError reports a broken binding independently of adapter
// availability, so local checks can reject the same invalid declarations.
func (a Adapters) RegistrationError(name string) error {
	return a.byName[name].invalid
}

// A nil interface means this build knows the backend but lacks an adapter.
// A typed nil is a broken registration. Do not call Declaration on it.
func matchesDeclaration(declared backend.Declaration, b backend.Backend) bool {
	if b == nil {
		return true
	}
	v := reflect.ValueOf(b)
	switch v.Kind() {
	case reflect.Pointer, reflect.Func, reflect.Map, reflect.Slice, reflect.Chan:
		if v.IsNil() {
			return false
		}
	}
	return declared.Equal(b.Declaration())
}

func (l Lifecycle) creationAdapter(name string) (backend.Backend, error) {
	if err := backend.ValidateBackendName(name); err != nil {
		return nil, err
	}
	return l.Adapters.lookup(name)
}

func (a Adapters) lookup(name string) (backend.Backend, error) {
	entry, known := a.byName[name]
	if !known {
		return nil, adapterFailure{
			problem: UnrecognizedBackend,
			message: fmt.Sprintf("this build does not recognize backend %q", name),
		}
	}
	if entry.invalid != nil {
		return nil, entry.invalid
	}
	if entry.backend == nil {
		return nil, adapterFailure{
			problem: MissingAdapter,
			message: fmt.Sprintf("the adapter for backend %q is unavailable in this build", name),
		}
	}
	return entry.backend, nil
}

// AdapterError identifies the record that a missing or invalid adapter
// prevented the caller from using.
type AdapterError struct {
	Record Record
	Path   string
	cause  error
}

func (e *AdapterError) Error() string { return e.cause.Error() }
func (e *AdapterError) Unwrap() error { return e.cause }

// Problem identifies the recovery steps for this adapter failure.
func (e *AdapterError) Problem() AdapterProblem { return AdapterProblemOf(e.cause) }

func (l Lifecycle) unavailableAdapter(record Record, err error) error {
	return &AdapterError{Record: record, Path: filepath.Join(l.Dir, recordFile(record.Name)), cause: err}
}
