package definition

import (
	"reflect"
	"strings"
	"testing"
)

func TestBuildTimeHostsAreTheListedOnesAndTheHostsOfDownloads(t *testing.T) {
	definition := mustParse(t, minimal+`steps:
  - download:
      url: https://Downloads.Example.com/uv
      sha256: `+checksum+`
      to: /usr/local/bin/uv
  - download:
      url: https://astral.sh/uv/install.tar.gz
      sha256: `+checksum+`
      to: /opt/uv.tar.gz
hosts:
  build:
    - pypi.org
    - files.pythonhosted.org
    - astral.sh
    - PyPI.org
`)

	got := definition.BuildHosts()

	want := []string{"astral.sh", "downloads.example.com", "files.pythonhosted.org", "pypi.org"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("build-time hosts = %q, want %q", got, want)
	}
}

func TestRuntimeHostsAreTheListedOnesAlone(t *testing.T) {
	definition := mustParse(t, minimal+`steps:
  - download:
      url: https://downloads.example.com/agent
      sha256: `+checksum+`
      to: /usr/local/bin/agent
hosts:
  build:
    - registry.npmjs.org
  runtime:
    - statsig.anthropic.com
    - api.anthropic.com
    - API.anthropic.com
`)

	got := definition.RuntimeHosts()

	want := []string{"api.anthropic.com", "statsig.anthropic.com"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("runtime hosts = %q, want %q", got, want)
	}
}

// A sandbox is closed by default: a definition that names no host opens none.
func TestDefinitionThatNamesNoHostHasNone(t *testing.T) {
	definition := mustParse(t, minimal+"steps:\n  - run: make install\n")

	if build, runtime := definition.BuildHosts(), definition.RuntimeHosts(); len(build) != 0 || len(runtime) != 0 {
		t.Errorf("build-time hosts = %q, runtime hosts = %q; want none", build, runtime)
	}
}

// Each mistake gets the sentence that names it.
func TestListedHostThatIsNoFullHostNameIsRejected(t *testing.T) {
	const (
		address  = `is an address; write the host name without the part up to "://" and without a path`
		ip       = `is an IP address; a host is given by its name`
		likeIP   = `ends in a part that starts with a digit, as an IP address does; a host is given by its name`
		noDot    = `has no dot; a full host name has at least two parts, such as example.com`
		other    = `holds a letter from beyond a to z; such a name is written in its ASCII form, which starts with "xn--"`
		twoDots  = `starts with a dot or has two dots in a row`
		hyphen   = `has a part between its dots that starts or ends with a hyphen`
		itself   = `ends in "localhost", which always means the machine itself`
		tooLong  = `has a part between its dots that is longer than 63 characters`
		longName = `is longer than 253 characters`
	)
	for host, wrong := range map[string]string{
		"https://pypi.org": address,
		"pypi.org:443":     `holds a port; write the host name without the ":" and the number`,
		"pypi.org/simple":  `holds a path; write the host name without the "/" and what follows it`,
		"*.pypi.org":       `is a pattern; name every host by its full name, without "*"`,
		"10.0.0.1":         ip,
		"[::1]":            ip,
		"::1":              ip,
		"2130706433":       noDot,
		"0x7f.0.0.1":       likeIP,
		"example.123":      likeIP,
		"localhost":        noDot,
		"a.localhost":      itself,
		"a.LocalHost":      itself,
		"pypi.org.":        `ends with a dot; remove the dot`,
		"pypi..org":        twoDots,
		".pypi.org":        twoDots,
		"py_pi.org":        `holds the character "_"; a host name holds letters from a to z, digits, hyphens and dots`,
		"py pi.org":        `holds the character " "; a host name holds letters from a to z, digits, hyphens and dots`,
		"-a.example.com":   hyphen,
		"a-.example.com":   hyphen,
		"bücher.example":   other,
		// The Kelvin sign and the dotted capital I turn into "k" and "i"
		// when text is put in lower case.
		"evil.\u212aom.example.com":                            other,
		"ex\u0130t.com":                                        other,
		strings.Repeat("a", 64) + ".example.com":               tooLong,
		strings.Repeat(strings.Repeat("a", 60)+".", 5) + "com": longName,
	} {
		t.Run(host, func(t *testing.T) {
			wantProblems(t, minimal+"hosts:\n  runtime:\n    - \""+host+"\"\n",
				`line 8: a host under "runtime" must be a full host name alone, such as api.example.com, but `+quoted(host)+" "+wrong)
		})
	}
}

// Names for private use, such as the registry of a team, are full host
// names like any other.
func TestHostNamesInEitherCaseAndForPrivateUseAreRead(t *testing.T) {
	definition := mustParse(t, minimal+"hosts:\n  build:\n    - Registry.Corp.Internal\n    - xn--bcher-kva.example\n    - "+
		strings.Repeat("a", 63)+".example.com\n")

	want := []string{strings.Repeat("a", 63) + ".example.com", "registry.corp.internal", "xn--bcher-kva.example"}
	if got := definition.BuildHosts(); !reflect.DeepEqual(got, want) {
		t.Errorf("build-time hosts = %q, want %q", got, want)
	}
}

func TestHostsThatAreNotTwoListsOfNamesAreRejected(t *testing.T) {
	for name, tc := range map[string]struct{ hosts, want string }{
		"unknown field": {
			"  install: [pypi.org]\n",
			`line 7: unknown field "install" in field "hosts"; its fields are build and runtime`,
		},
		"a list": {
			"  - pypi.org\n",
			`line 7: field "hosts" must be a set of fields, each written as "field: value" (the fields build and runtime), not a list`,
		},
		"one name": {
			"  build: pypi.org\n",
			`line 7: field "build" must be a list, each entry on a line of its own that starts with "- ", not a single value`,
		},
		"a number": {
			"  build:\n    - 42\n",
			`line 8: a host under "build" must be a full host name alone, such as api.example.com, but "42" has no dot; a full host name has at least two parts, such as example.com`,
		},
		"a boolean": {
			"  build: [true]\n",
			`line 7: a host under "build" must be a full host name alone, such as api.example.com, but "true" has no dot; a full host name has at least two parts, such as example.com`,
		},
		"a decimal number": {
			"  runtime: [1.5]\n",
			`line 7: a host under "runtime" must be a full host name alone, such as api.example.com, but "1.5" ends in a part that starts with a digit, as an IP address does; a host is given by its name`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			wantProblems(t, minimal+"hosts:\n"+tc.hosts, tc.want)
		})
	}
}

func TestNumericLookingHostNameNeedsQuotes(t *testing.T) {
	wantProblems(t, minimal+"hosts:\n  build: [1.e3]\n",
		`line 7: a host under "build" must be text. YAML interprets this unquoted value as a number. Write "1.e3" with the quotes`)
	definition := mustParse(t, minimal+"hosts:\n  build: [\"1.e3\"]\n")
	if got := definition.BuildHosts(); !reflect.DeepEqual(got, []string{"1.e3"}) {
		t.Errorf("build-time hosts = %q, want [1.e3]", got)
	}
}
