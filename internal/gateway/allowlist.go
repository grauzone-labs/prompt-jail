package gateway

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strings"
)

// AllowList is the set of host names a sandbox may reach. It holds whole
// host names: "example.com" allows neither "www.example.com" nor any other
// name below it. A nil *AllowList allows nothing.
type AllowList struct {
	names map[string]struct{}
}

// An EntryError says why one line of an allow-list holds no host name.
type EntryError struct {
	// Line is the number of the line, from 1.
	Line int
	// Text is the line, or empty for a line too long to keep.
	Text string
	// Problem completes the sentence that begins with the line.
	Problem string
}

// Error quotes the line, which escapes control characters in it.
func (e *EntryError) Error() string {
	if e.Text == "" {
		return fmt.Sprintf("line %d %s", e.Line, e.Problem)
	}
	return fmt.Sprintf("line %d: %q %s", e.Line, e.Text, e.Problem)
}

// byteOrderMark is the invisible character that some editors on Windows put
// at the beginning of a text file.
const byteOrderMark = "\ufeff"

// ParseAllowList reads an allow-list: one host name per line. Empty lines and
// lines that start with # are skipped.
//
// When lines hold no host name, the error lists every one of them as an
// *EntryError. Any other error means that r could not be read.
func ParseAllowList(r io.Reader) (*AllowList, error) {
	list := &AllowList{names: make(map[string]struct{})}
	var problems []error
	lines := bufio.NewScanner(r)
	number := 1
	for ; lines.Scan(); number++ {
		line := lines.Text()
		if number == 1 {
			if strings.HasPrefix(line, "\xff\xfe") || strings.HasPrefix(line, "\xfe\xff") {
				return nil, &EntryError{Line: 1, Problem: "begins with a UTF-16 byte order mark; save the allow-list as UTF-8"}
			}
			line = strings.TrimPrefix(line, byteOrderMark)
		}
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, err := entry(line)
		if err != nil {
			problems = append(problems, &EntryError{Line: number, Text: line, Problem: err.Error()})
			continue
		}
		list.names[name] = struct{}{}
	}
	switch err := lines.Err(); {
	case errors.Is(err, bufio.ErrTooLong):
		// The scanner stops at a line it cannot hold; the lines behind it
		// stay unread.
		problems = append(problems, &EntryError{Line: number, Problem: "is far longer than a host name can be; the lines after it were not read"})
	case err != nil:
		return nil, err
	}
	if len(problems) > 0 {
		return nil, errors.Join(problems...)
	}
	return list, nil
}

// entry returns the host name that a line of an allow-list holds. For the
// things a person is likely to write in place of a host name, the error says
// what to write. It reads as the end of a sentence that begins with the
// line.
func entry(line string) (string, error) {
	name, err := NormalizeHostName(line)
	if err == nil {
		if problem := nameRestriction(name).configurationProblem(); problem != "" {
			return "", errors.New(problem)
		}
		return name, nil
	}
	if errors.Is(err, errIsAddress) {
		return name, err
	}
	if _, err := netip.ParseAddr(strings.Trim(line, "[]")); err == nil {
		return "", errIsAddress // an IPv6 address in brackets, as in an address of a page
	}
	if _, err := netip.ParsePrefix(line); err == nil {
		return "", errors.New("is a range of addresses, not a host name; the allow-list holds host names only")
	}
	switch {
	case strings.Contains(line, "#"):
		return "", errors.New("has a comment after the host name; put a comment on a line of its own")
	case strings.ContainsAny(line, " \t"):
		return "", errors.New("has a space or tab in it; write one host name per line")
	case strings.Contains(line, "*"):
		return "", errors.New(`has a "*"; the allow-list holds whole host names, without wildcards`)
	case strings.Contains(line, "/"):
		return "", errors.New("is the address of a page; write the host name alone, such as example.com")
	case strings.Contains(line, ":"):
		return "", errors.New("names a port: write the host name alone, such as example.com, or configure a TCP forward for the port")
	}
	return "", err
}

// Len returns the number of host names on the list.
func (l *AllowList) Len() int {
	if l == nil {
		return 0
	}
	return len(l.names)
}

// allowed returns the host that a DNS query, a TLS handshake or an HTTP
// request named, in the form NormalizeHostName gives it, and whether the list holds
// it. Text that is not a host name is never allowed.
func (l *AllowList) allowed(named string) (string, bool) {
	name, err := NormalizeHostName(named)
	if err != nil {
		return "", false
	}
	if l == nil {
		return name, false
	}
	_, ok := l.names[name]
	return name, ok
}

// Limits of a host name in DNS.
const (
	maxNameLength  = 253
	maxLabelLength = 63
)

var errIsAddress = errors.New("is an address, not a host name")

// NormalizeHostName returns name in the form the gateway compares host names in:
// lower case, without the dot that may end a name in DNS. The error says why
// name is not a host name; it reads as the end of a sentence that begins
// with the name.
//
// A host name is made of the letters a to z in either case, digits and
// hyphens, in parts that dots separate. An address such as 192.0.2.1 is not
// a host name, and neither is anything a program could read as one, such as
// "127.1": the gateway forwards to hosts by name only.
//
// Only those characters pass. The name is checked before its case is
// changed: Go's general lower-casing turns a few characters outside ASCII,
// such as the Kelvin sign, into ASCII letters, and a name with such a
// character must not become an allowed one.
func NormalizeHostName(name string) (string, error) {
	if name == "." {
		return "", errors.New("is a dot alone and names no host")
	}
	if name == "" {
		return "", errors.New("is empty")
	}
	name = strings.TrimSuffix(name, ".")
	if len(name) > maxNameLength {
		return "", fmt.Errorf("is longer than %d characters", maxNameLength)
	}
	if _, err := netip.ParseAddr(name); err == nil {
		return "", errIsAddress
	}
	parts := strings.Split(name, ".")
	for _, part := range parts {
		if err := checkPart(part); err != nil {
			return "", err
		}
	}
	name = lowerASCII(name)
	if endsInNumber(name[strings.LastIndexByte(name, '.')+1:]) {
		return "", errors.New("ends in a number, as an address does; a host name ends in a name such as com")
	}
	return name, nil
}

// checkPart checks one part of a host name: what stands between two dots.
// DNS calls it a label.
func checkPart(part string) error {
	switch {
	case part == "":
		return errors.New("has an empty part between two dots, or starts with a dot")
	case len(part) > maxLabelLength:
		return fmt.Errorf("has a part longer than %d characters", maxLabelLength)
	case part[0] == '-' || part[len(part)-1] == '-':
		return errors.New("has a part that starts or ends with a hyphen")
	}
	for _, c := range []byte(part) {
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9', c == '-':
		case c >= 0x80:
			return errors.New(notAHostName + `; write a name with other letters in its ASCII form, which begins with "xn--" (Punycode)`)
		default:
			return errors.New(notAHostName)
		}
	}
	return nil
}

// notAHostName is the problem of a name with a character that host names do
// not have.
const notAHostName = "has a character that a host name cannot have: a host name is made of the letters a to z, digits, hyphens and dots"

// lowerASCII turns the letters A to Z into lower case and leaves every other
// byte as it is.
func lowerASCII(s string) string {
	lowered := []byte(s)
	for i, c := range lowered {
		if 'A' <= c && c <= 'Z' {
			lowered[i] = c + ('a' - 'A')
		}
	}
	return string(lowered)
}

// endsInNumber reports whether a program could read the last part of a name
// as the last number of an IPv4 address: digits only, or 0x and hexadecimal
// digits.
func endsInNumber(part string) bool {
	if digits, ok := strings.CutPrefix(part, "0x"); ok {
		return strings.Trim(digits, "0123456789abcdef") == ""
	}
	return strings.Trim(part, "0123456789") == ""
}
