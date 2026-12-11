// Package hostname validates and normalizes gateway host names.
package hostname

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
)

// Limits of a host name in DNS.
const (
	maxNameLength  = 253
	maxLabelLength = 63
)

// ErrAddress reports that the input was an IP address.
var ErrAddress = errors.New("is an address, not a host name")

// Normalize returns a host name in canonical form:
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
func Normalize(name string) (string, error) {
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
		return "", ErrAddress
	}
	parts := strings.Split(name, ".")
	for _, part := range parts {
		if err := checkPart(part); err != nil {
			return "", err
		}
	}
	name = strings.ToLower(name)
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

// endsInNumber reports whether a program could read the last part of a name
// as the last number of an IPv4 address: digits only, or 0x and hexadecimal
// digits.
func endsInNumber(part string) bool {
	if digits, ok := strings.CutPrefix(part, "0x"); ok {
		return strings.Trim(digits, "0123456789abcdef") == ""
	}
	return strings.Trim(part, "0123456789") == ""
}
