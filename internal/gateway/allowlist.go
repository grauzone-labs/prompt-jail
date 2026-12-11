package gateway

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strings"

	"github.com/grauzone-labs/prompt-jail/internal/gateway/hostname"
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
	name, err := hostname.Normalize(line)
	if err == nil {
		if problem := nameRestriction(name).configurationProblem(); problem != "" {
			return "", errors.New(problem)
		}
		return name, nil
	}
	if errors.Is(err, hostname.ErrAddress) {
		return name, err
	}
	if _, err := netip.ParseAddr(strings.Trim(line, "[]")); err == nil {
		return "", hostname.ErrAddress // an IPv6 address in brackets, as in an address of a page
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
// request named, in normalized form, and whether the list holds
// it. Text that is not a host name is never allowed.
func (l *AllowList) allowed(named string) (string, bool) {
	name, err := hostname.Normalize(named)
	if err != nil {
		return "", false
	}
	if l == nil {
		return name, false
	}
	_, ok := l.names[name]
	return name, ok
}
