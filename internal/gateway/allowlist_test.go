package gateway

import (
	"errors"
	"strings"
	"testing"
	"testing/iotest"
)

func TestAllowListHoldsOneHostNamePerLine(t *testing.T) {
	list, err := ParseAllowList(strings.NewReader(`# The hosts an agent needs
api.example.com

  registry.example.org.
API.Example.com
xn--bcher-kva.example
kiosk.example
`))
	if err != nil {
		t.Fatal(err)
	}

	if list.Len() != 4 {
		t.Errorf("the list holds %d host names, want 4: one name was given twice", list.Len())
	}
	for named, want := range map[string]bool{
		"api.example.com":          true,
		"API.EXAMPLE.COM.":         true, // DNS compares names without regard to case or a final dot
		"registry.example.org":     true,
		"xn--bcher-kva.example":    true,
		"example.com":              false, // above a listed name
		"www.api.example.com":      false, // below a listed name
		"api.example.com.evil.net": false,
		"apiXexample.com":          false,
		// The Kelvin sign and the dotted capital I: Go's general
		// lower-casing would turn them into the letters k and i.
		"api.example.\u212aom": false,
		"ap\u0130.example.com": false,
		"\u212aiosk.example":   false,
		"kiosk.example":        true,
		"":                     false,
		".":                    false,
	} {
		if _, got := list.allowed(named); got != want {
			t.Errorf("allowed(%q) = %v, want %v", named, got, want)
		}
	}
}

// The gateway returns the name in the spelling of the allow-list, whatever
// the spelling it was asked with: that is the name it then looks up.
func TestAllowedNameIsReturnedInLowerCaseWithoutTheFinalDot(t *testing.T) {
	list := allowList(t, "API.Example.com")

	if name, allowed := list.allowed("Api.EXAMPLE.com."); !allowed || name != "api.example.com" {
		t.Errorf(`allowed("Api.EXAMPLE.com.") = %q, %v, want "api.example.com", true`, name, allowed)
	}
}

// Editors on Windows may begin a text file with an invisible character, the
// byte order mark, and end its lines with a carriage return.
func TestAllowListWrittenOnWindowsIsRead(t *testing.T) {
	list, err := ParseAllowList(strings.NewReader("\ufeffapi.example.com\r\nregistry.example.org\r\n"))
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"api.example.com", "registry.example.org"} {
		if _, allowed := list.allowed(name); !allowed {
			t.Errorf("%s is not allowed, want it read from the file", name)
		}
	}
}

func TestAllowListThatIsNilAllowsNothing(t *testing.T) {
	var list *AllowList

	if _, allowed := list.allowed("example.com"); allowed || list.Len() != 0 {
		t.Errorf("a missing allow-list allows example.com or holds %d names, want nothing", list.Len())
	}
}

func TestAllowListReportsEveryLineThatIsNoHostName(t *testing.T) {
	_, err := ParseAllowList(strings.NewReader("api.example.com\n*.example.com\n\nhttps://example.com/path\nexample.com:5432\n192.0.2.1\n"))

	want := `line 2: "*.example.com" has a "*"; the allow-list holds whole host names, without wildcards
line 4: "https://example.com/path" is the address of a page; write the host name alone, such as example.com
line 5: "example.com:5432" names a port: write the host name alone, such as example.com, or configure a TCP forward for the port
line 6: "192.0.2.1" is an address, not a host name`
	if err == nil || err.Error() != want {
		t.Errorf("error:\n%v\nwant:\n%s", err, want)
	}
}

func TestEntryThatIsNoHostNameIsRefused(t *testing.T) {
	for entry, want := range map[string]string{
		"192.0.2.1":                           "is an address, not a host name",
		"2001:db8::1":                         "is an address, not a host name",
		"[2001:db8::1]":                       "is an address, not a host name",
		"10.0.0.0/8":                          "is a range of addresses, not a host name; the allow-list holds host names only",
		"2001:db8::/32":                       "is a range of addresses, not a host name; the allow-list holds host names only",
		"example.com # the API":               "has a comment after the host name; put a comment on a line of its own",
		"example.com:5432":                    "names a port: write the host name alone, such as example.com, or configure a TCP forward for the port",
		"LOCALHOST.":                          "points to loopback: use a host name outside the gateway",
		"db.localhost":                        "points to loopback: use a host name outside the gateway",
		"https://example.com":                 "is the address of a page; write the host name alone, such as example.com",
		"\u212aiosk.example":                  `has a character that a host name cannot have: a host name is made of the letters a to z, digits, hyphens and dots; write a name with other letters in its ASCII form, which begins with "xn--" (Punycode)`,
		"127.1":                               "ends in a number, as an address does; a host name ends in a name such as com",
		"example.0x7f":                        "ends in a number, as an address does; a host name ends in a name such as com",
		"2130706433":                          "ends in a number, as an address does; a host name ends in a name such as com",
		"example..com":                        "has an empty part between two dots, or starts with a dot",
		".":                                   "is a dot alone and names no host",
		".example.com":                        "has an empty part between two dots, or starts with a dot",
		"-example.com":                        "has a part that starts or ends with a hyphen",
		"example-.com":                        "has a part that starts or ends with a hyphen",
		"exa mple.com":                        "has a space or tab in it; write one host name per line",
		"exa\tmple.com":                       "has a space or tab in it; write one host name per line",
		"example_host.com":                    `has a character that a host name cannot have: a host name is made of the letters a to z, digits, hyphens and dots`,
		"bücher.example":                      `has a character that a host name cannot have: a host name is made of the letters a to z, digits, hyphens and dots; write a name with other letters in its ASCII form, which begins with "xn--" (Punycode)`,
		"example.com/path":                    "is the address of a page; write the host name alone, such as example.com",
		strings.Repeat("a", 64) + ".example":  "has a part longer than 63 characters",
		strings.Repeat("a.", 127) + "example": "is longer than 253 characters",
	} {
		_, err := ParseAllowList(strings.NewReader(entry))

		if prefix := `line 1: "`; err == nil || !strings.HasPrefix(err.Error(), prefix) || !strings.HasSuffix(err.Error(), `" `+want) {
			t.Errorf("entry %q: error %v, want one that ends in %q", entry, err, want)
		}
	}
}

func TestAllowListReportsAUTF16File(t *testing.T) {
	for _, file := range []string{"\xff\xfea\x00\n\x00", "\xfe\xff\x00a\x00\n"} {
		_, err := ParseAllowList(strings.NewReader(file))
		if want := "line 1 begins with a UTF-16 byte order mark; save the allow-list as UTF-8"; err == nil || err.Error() != want {
			t.Errorf("error = %v, want %q", err, want)
		}
	}
}

// A control character in an entry cannot steer the terminal on which the
// error is shown.
func TestErrorForAnEntryEscapesControlCharacters(t *testing.T) {
	_, err := ParseAllowList(strings.NewReader("exam\x1b[31mple.com"))

	if want := `line 1: "exam\x1b[31mple.com" has a character that a host name cannot have: a host name is made of the letters a to z, digits, hyphens and dots`; err == nil || err.Error() != want {
		t.Errorf("error = %v, want %s", err, want)
	}
}

// A line that no host name could fill is reported as a line of the list, in
// words a person understands, with its number.
func TestLineFarLongerThanAHostNameIsReported(t *testing.T) {
	_, err := ParseAllowList(strings.NewReader("api.example.com\n" + strings.Repeat("a", 70000) + "\nregistry.example.org\n"))

	want := "line 2 is far longer than a host name can be; the lines after it were not read"
	var problem *EntryError
	if !errors.As(err, &problem) || err.Error() != want {
		t.Errorf("error = %v, want an EntryError: %s", err, want)
	}
}

// An allow-list that cannot be read is not an allow-list with wrong lines:
// the two errors are told apart.
func TestAllowListThatCannotBeReadIsNotReportedAsInvalid(t *testing.T) {
	failure := errors.New("the disk is gone")

	_, err := ParseAllowList(iotest.ErrReader(failure))

	var problem *EntryError
	if !errors.Is(err, failure) || errors.As(err, &problem) {
		t.Errorf("error = %v, want the read error and no EntryError", err)
	}
}

func TestInvalidLinesAreReportedAsEntryErrors(t *testing.T) {
	_, err := ParseAllowList(strings.NewReader("api.example.com\n*.example.com\n"))

	var problem *EntryError
	if !errors.As(err, &problem) || problem.Line != 2 || problem.Text != "*.example.com" {
		t.Errorf("error = %#v, want an EntryError for line 2", problem)
	}
}
