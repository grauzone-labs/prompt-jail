package backend

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Capability is something a backend declares it can do. Its text is the
// name of the capability as a user sees it.
type Capability string

// CanShareFolders is the capability to share a folder from the workstation
// with a sandbox. A backend that runs sandboxes on another machine does not
// have it.
const CanShareFolders Capability = "shared-folders"

// KnownCapabilities returns every capability there is, in the order in
// which a user sees them.
//
// A new capability needs five things:
//
//  1. Its name in the list below. Without it, a declaration that names the
//     capability is not valid.
//  2. A clause in SandboxRequest.needs, which says what kind of request
//     needs the capability. Without it, no request is refused for the
//     capability, and the second rule of point 3 fails against the fake
//     backend.
//  3. Two rules in the contract suite of package backendtest: one for a
//     backend that declares the capability, which must do what it declared,
//     and one for a backend that does not, which must refuse. A test fails
//     for a capability without both.
//  4. The fake backend of package fake does what the capability says, and
//     its test runs the suite with the capability and without it.
//     Otherwise one of the two rules is skipped for every backend there is.
//  5. A sentence for the user in capabilityMeaning in package cli. A test
//     fails for a capability without one.
func KnownCapabilities() []Capability {
	return []Capability{CanShareFolders}
}

// Declaration is what a backend declares about itself. It needs no running
// backend, so prompt-jail can show it and decide by it before it reaches the
// backend.
type Declaration struct {
	// Name is the name of the backend as a user types it, such as "podman".
	Name string
	// Description says in a few words, for a user, what runs the sandboxes
	// of the backend, such as "Podman on Linux".
	Description string
	// Capabilities are the capabilities the backend has.
	Capabilities []Capability
}

// The largest numbers of characters of the name and of the description of a
// backend.
const (
	maxNameLength        = 32
	maxDescriptionLength = 60
)

// Validate returns nil when d is a declaration that prompt-jail accepts, and
// otherwise an error that says what is wrong with it:
//
//   - Name is 1 to 32 characters long, consists of the lowercase letters a
//     to z, the digits 0 to 9 and hyphens, and neither starts nor ends with
//     a hyphen.
//   - Description is 1 to 60 characters long and consists of characters
//     that can be printed, on one line, with no space at either end.
//   - Capabilities holds known capabilities, each at most once.
func (d Declaration) Validate() error {
	if err := ValidateBackendName(d.Name); err != nil {
		return err
	}
	if !isOneLine(d.Description, maxDescriptionLength) {
		return fmt.Errorf("the description %q of the backend %q is not 1 to %d printable characters on one line, with no space at either end", d.Description, d.Name, maxDescriptionLength)
	}
	for i, capability := range d.Capabilities {
		if !slices.Contains(KnownCapabilities(), capability) {
			return fmt.Errorf("the backend %q declares the capability %q, which is not one of the known capabilities", d.Name, string(capability))
		}
		if slices.Contains(d.Capabilities[:i], capability) {
			return fmt.Errorf("the backend %q declares the capability %q twice", d.Name, string(capability))
		}
	}
	return nil
}

// ValidateBackendName checks the spelling used for backend declarations and
// the backend named in a sandbox record.
func ValidateBackendName(name string) error {
	if !isName(name, maxNameLength) {
		return fmt.Errorf("the name %q of the backend is not 1 to %d lowercase letters a to z, digits 0 to 9 and hyphens, with no hyphen at either end", name, maxNameLength)
	}
	return nil
}

// isOneLine reports whether s is 1 to max characters long and consists of
// characters that can be printed, with no space at either end. A line break
// and a tab are not among them, and neither is a byte that is not valid
// UTF-8: some terminals obey such a byte.
func isOneLine(s string, max int) bool {
	if s == "" || !utf8.ValidString(s) || utf8.RuneCountInString(s) > max || strings.TrimSpace(s) != s {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool { return !strconv.IsPrint(r) })
}

// Has reports whether the backend has declared the capability c.
func (d Declaration) Has(c Capability) bool {
	return slices.Contains(d.Capabilities, c)
}

// Equal reports whether d and other declare the same.
func (d Declaration) Equal(other Declaration) bool {
	return d.Name == other.Name && d.Description == other.Description && slices.Equal(d.Capabilities, other.Capabilities)
}

// MissingCapabilityError is the refusal of a request that needs a
// capability the backend has not declared. Find it with errors.As.
type MissingCapabilityError struct {
	// Backend is the name of the backend.
	Backend string
	// Capability is the capability that the request needs.
	Capability Capability
}

func (e *MissingCapabilityError) Error() string {
	return fmt.Sprintf("the backend %q does not have the capability %q", e.Backend, string(e.Capability))
}

// needs returns the capabilities a backend must have declared to create the
// sandbox of the request, in the order of KnownCapabilities.
func (r SandboxRequest) needs() []Capability {
	var needs []Capability
	if len(r.SharedFolders) > 0 {
		needs = append(needs, CanShareFolders)
	}
	return needs
}

// CheckRequest returns nil when a backend with the declaration d may be
// asked to create the sandbox of the request. Otherwise it returns the
// reason: an error that wraps ErrInvalidID when the identifier is not
// valid, an error for an invalid sandbox name, or a *MissingCapabilityError
// for the first required capability the backend has not declared.
//
// Every adapter calls CheckRequest in Create before it reaches its backend,
// so that all backends refuse the same requests for the same reasons.
func CheckRequest(d Declaration, request SandboxRequest) error {
	if err := request.ID.Validate(); err != nil {
		return err
	}
	if err := request.EffectiveName().Validate(); err != nil {
		return err
	}
	for _, needed := range request.needs() {
		if !d.Has(needed) {
			return &MissingCapabilityError{Backend: d.Name, Capability: needed}
		}
	}
	return nil
}
