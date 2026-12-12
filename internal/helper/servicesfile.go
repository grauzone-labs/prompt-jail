//go:build linux && !android && (amd64 || arm64)

package helper

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
)

// The services file tells the helper which services to supervise. A
// definition declares the services of its component; prompt-jail will write
// the services of the installed components into this file. It is JSON with
// one field, "services": a list of declarations.

// To add a field to a declaration: add it to the type declaration with its
// JSON name, check it in check, say what kind of value it must be in
// wrongValue, add it to the list of fields in the message of notUnderstood
// for an unknown field, describe it under "The services file" in
// docs/helper.md, and test what the helper refuses in startup_test.go.

// declaration is one service of the services file: a program that the
// helper starts, watches and stops.
type declaration struct {
	// Name is how requests and reports name the service.
	Name string `json:"name"`
	// Command is the program, as an absolute path, and its arguments.
	Command []string `json:"command"`
	// User is the login name of the user the service runs as.
	User string `json:"user"`
}

// A service name is made of lower-case letters, digits and single hyphens
// between them, such as "web-interface". A name of this form is one word of
// a request and needs no quoting anywhere.
var serviceName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// longestServiceName is the greatest length of a service name.
const longestServiceName = 64

// loadServices reads the services file at path. Without a path, no service
// is declared.
func loadServices(path string) ([]declaration, error) {
	if path == "" {
		return nil, nil
	}
	content, err := readProtectedFile(path)
	if err != nil {
		return nil, fmt.Errorf("services file: %w", err)
	}
	declarations, err := parseServices(content)
	if err != nil {
		return nil, fmt.Errorf("services file %s: %w", path, err)
	}
	return declarations, nil
}

func parseServices(content []byte) ([]declaration, error) {
	var file struct {
		Services *[]declaration `json:"services"`
	}
	decoder := json.NewDecoder(bytes.NewReader(content))
	// A field the helper does not know is a mistake in the file, or a file
	// written for another version of the helper.
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&file); err != nil {
		return nil, notUnderstood(content, err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("not understood: something follows the JSON object; the file holds one object and nothing else")
	}
	if file.Services == nil {
		return nil, errors.New(`the field "services" is missing: the file is an object with that one field, a list`)
	}
	seen := map[string]bool{}
	for position, service := range *file.Services {
		number := position + 1
		if err := service.checkName(); err != nil {
			return nil, fmt.Errorf("service %d: %w", number, err)
		}
		if seen[service.Name] {
			return nil, fmt.Errorf("service %d: the name %q is used twice", number, service.Name)
		}
		seen[service.Name] = true
		if err := service.check(); err != nil {
			return nil, fmt.Errorf("service %d (%q): %w", number, service.Name, err)
		}
	}
	return *file.Services, nil
}

// notUnderstood words an error of Go's JSON package for someone who writes
// a services file. The package speaks of Go types and gives a position as a
// number of bytes.
func notUnderstood(content []byte, err error) error {
	var (
		syntax    *json.SyntaxError
		wrongType *json.UnmarshalTypeError
	)
	switch {
	case len(bytes.TrimSpace(content)) == 0:
		return errors.New("the file is empty")
	case errors.As(err, &syntax):
		return fmt.Errorf("not valid JSON in line %d: %s", lineOf(content, syntax.Offset), syntax.Error())
	case errors.Is(err, io.ErrUnexpectedEOF):
		return errors.New("not valid JSON: the file ends in the middle")
	case errors.As(err, &wrongType):
		return fmt.Errorf("line %d: %s", lineOf(content, wrongType.Offset), wrongValue(wrongType))
	}
	// The package has no type for a field it does not know.
	if field, found := strings.CutPrefix(err.Error(), "json: unknown field "); found {
		return fmt.Errorf(`unknown field %s: the file has the field "services", and a service has the fields "name", "command" and "user"`, field)
	}
	return fmt.Errorf("not understood: %w", err)
}

// wrongValue explains the expected type. The default JSON decoder includes
// list indices in error paths (services.0.command). The legacy decoder
// (GOEXPERIMENT=nojsonv2) reports field names only (services.command).
func wrongValue(wrongType *json.UnmarshalTypeError) string {
	switch wrongType.Field {
	case "":
		return "the file must hold one object, in { and }"
	case "services":
		if wrongType.Type.Kind() == reflect.Struct {
			return "each service must be an object, in { and }"
		}
		return `the field "services" must be a list, in [ and ]`
	}
	_, path, _ := strings.Cut(wrongType.Field, ".")
	field, rest, _ := strings.Cut(path, ".")
	prefix := ""
	if position, err := strconv.Atoi(field); err == nil {
		if rest == "" {
			return fmt.Sprintf("service %d must be an object, in { and }", position+1)
		}
		prefix = fmt.Sprintf("service %d: ", position+1)
		field, _, _ = strings.Cut(rest, ".")
	}
	if field == "command" {
		return prefix + `the field "command" must be a list of texts in quotes: the program and its arguments`
	}
	return prefix + fmt.Sprintf("the field %q must be a text in quotes", field)
}

// lineOf returns the line of the last byte counted in the JSON decoder's
// error offset. Count only earlier newlines so that a syntax error on a
// newline names the line it ends.
func lineOf(content []byte, offset int64) int {
	offset = min(max(offset, 1)-1, int64(len(content)))
	return 1 + bytes.Count(content[:offset], []byte("\n"))
}

// checkName reports what is wrong with the name of a declaration.
func (d declaration) checkName() error {
	switch {
	case d.Name == "":
		return errors.New(`the field "name" is missing`)
	case len(d.Name) > longestServiceName || !serviceName.MatchString(d.Name):
		return fmt.Errorf("the name %q is not allowed: use at most %d lower-case letters, digits and single hyphens between them, such as %q",
			d.Name, longestServiceName, "web-interface")
	}
	return nil
}

// check reports what is wrong with the other fields of a declaration.
func (d declaration) check() error {
	switch {
	case len(d.Command) == 0:
		return errors.New(`the field "command" is missing or empty: give the program and its arguments as a list`)
	case d.Command[0] == "":
		return errors.New(`the field "command" begins with an empty text: its first entry is the program`)
	case !filepath.IsAbs(d.Command[0]):
		// The helper runs as root. It does not search the folders of PATH
		// for a program: what it found there would depend on the PATH it
		// was started with.
		return fmt.Errorf("the program %q is not an absolute path, such as %q", d.Command[0], "/usr/bin/"+filepath.Base(d.Command[0]))
	case d.User == "":
		return errors.New(`the field "user" is missing: name the user the service runs as`)
	}
	return nil
}
