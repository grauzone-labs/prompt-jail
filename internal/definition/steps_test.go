package definition

import (
	"reflect"
	"strings"
	"testing"
)

// checksum is the SHA-256 checksum of the empty file.
const checksum = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// withSteps returns the minimal definition with the given steps. The first
// line of steps is line 7 of the definition.
func withSteps(steps string) string {
	return minimal + "steps:\n" + steps
}

// stepsOf reads a valid definition with the given steps and returns them.
func stepsOf(t *testing.T, steps string) []Step {
	t.Helper()
	return mustParse(t, withSteps(steps)).Steps
}

func TestDownloadStepIsReadWithItsChecksum(t *testing.T) {
	got := stepsOf(t, `  - download:
      url: https://example.com/releases/uv-1.2.3
      sha256: `+checksum+`
      to: /usr/local/bin/uv
      mode: "0755"
`)

	want := []Step{DownloadStep{
		URL:    "https://example.com/releases/uv-1.2.3",
		SHA256: checksum,
		To:     "/usr/local/bin/uv",
		Mode:   "0755",
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("steps = %+v, want %+v", got, want)
	}
}

func TestDownloadWithoutAChecksumIsRejected(t *testing.T) {
	wantProblems(t, withSteps(`  - download:
      url: https://example.com/releases/uv-1.2.3
      to: /usr/local/bin/uv
`),
		`line 7: a download step needs the field "sha256" with the SHA-256 checksum of the file; a download that cannot be checked is not installed`)
}

func TestChecksumThatIsNoSHA256IsRejected(t *testing.T) {
	for name, tc := range map[string]struct{ value, want string }{
		"too short":    {checksum[:40], `line 9: field "sha256" must be a SHA-256 checksum, 64 characters from 0-9 and a-f. It has 40 characters`},
		"short number": {"1234", `line 9: field "sha256" must be a SHA-256 checksum, 64 characters from 0-9 and a-f. It has 4 characters`},
		"large number": {"1e999", `line 9: field "sha256" must be a SHA-256 checksum, 64 characters from 0-9 and a-f. It has 5 characters`},
		"not hex":      {"g" + checksum[1:], `line 9: field "sha256" must be a SHA-256 checksum, 64 characters from 0-9 and a-f. It holds other characters`},
		"empty":        {`""`, `line 9: field "sha256" is empty. Give it a value`},
		"no value":     {"", `line 9: field "sha256" has no value. Give it a value`},
		"prefixed":     {"sha256:" + checksum, `line 9: field "sha256" must be a SHA-256 checksum, 64 characters from 0-9 and a-f. It holds other characters`},
	} {
		t.Run(name, func(t *testing.T) {
			wantProblems(t, withSteps(`  - download:
      url: https://example.com/uv
      sha256: `+tc.value+`
      to: /usr/local/bin/uv
`), tc.want)
		})
	}
}

// Tools on Windows print a checksum in capital letters.
func TestChecksumInCapitalLettersIsReadAsTheSameChecksum(t *testing.T) {
	got := stepsOf(t, `  - download:
      url: https://example.com/uv
      sha256: `+strings.ToUpper(checksum)+`
      to: /usr/local/bin/uv
`)

	if download, ok := got[0].(DownloadStep); !ok || download.SHA256 != checksum {
		t.Errorf("steps = %+v, want a download with the checksum %s", got, checksum)
	}
}

func TestFileOfADownloadIsNotExecutableUnlessTheModeSaysSo(t *testing.T) {
	got := stepsOf(t, `  - download:
      url: https://example.com/uv
      sha256: `+checksum+`
      to: /usr/local/bin/uv
`)

	if download, ok := got[0].(DownloadStep); !ok || download.Mode != "0644" {
		t.Errorf("steps = %+v, want a download with the mode 0644", got)
	}
}

func TestUnknownFieldInAStepIsRejected(t *testing.T) {
	wantProblems(t, withSteps(`  - download:
      url: https://example.com/uv
      sha256: `+checksum+`
      to: /usr/local/bin/uv
      unpack: true
`),
		`line 11: unknown field "unpack" in a download step; its fields are url, sha256, to and mode`)
}

// Each mistake gets the sentence that names it.
func TestDownloadAddressThatIsNotAPlainHTTPSAddressIsRejected(t *testing.T) {
	const (
		noHTTPS   = `does not start with "https://". Write the HTTPS address of a file, such as https://example.com/downloads/tool`
		badEscape = `holds a "%" that does not start an escape for a printable ASCII character. Use escapes from %20 to %7E`
		allowed   = `. Behind the host name, an address in a definition holds letters from a to z, digits, the characters / . _ ~ - + , : @ = & ? and escapes from %20 to %7E`
		noPath    = `has no file path directly after the host name. Put a path that names a file, such as "/downloads/tool", before any "?" or "#"`
		noFile    = `has no file name at the end of its path. Use a path such as "/downloads/tool"`
		aFragment = `holds a part behind "#", which is never sent to the server. Remove it`
		anAddress = `names an IP address in place of a host. Use the host name`
	)
	badChar := func(position string) string {
		return "holds a character outside the allowed set at position " + position + allowed
	}
	for url, wrong := range map[string]string{
		"http://example.com/uv":             noHTTPS,
		"ftp://example.com/uv":              noHTTPS,
		"example.com/uv":                    noHTTPS,
		"HTTPS://example.com/uv":            noHTTPS,
		"https://example.com:8443/uv":       `holds a port behind the host name. Remove the ":" and the port number`,
		"https://[::1]/uv":                  anAddress,
		"https://[::1]:8443/uv":             anAddress,
		"https://example.com":               noPath,
		"https://example.com/":              noPath,
		"https://example.com/?token=1":      noPath,
		"https://example.com//?token=1":     noFile,
		"https://example.com/./?token=1":    noFile,
		"https://example.com/%2F?x=1":       noFile,
		"https://example.com/tool/%2e%2E":   noFile,
		"https:///uv":                       `names no host behind "https://". Put a full host name, such as example.com, directly after "https://"`,
		"https://example.com/uv#sha256=abc": aFragment,
		"https://example.com/a b":           `holds a space, which an address writes as %20` + allowed,
		// Characters that mean something to a shell, and a letter from
		// beyond a to z.
		"https://example.com/;sh":         badChar("21"),
		"https://example.com/$IFS":        badChar("21"),
		"https://example.com/'id'":        badChar("21"),
		"https://example.com/(uv)":        badChar("21"),
		"https://example.com/uv*":         badChar("23"),
		"https://example.com/uv!":         badChar("23"),
		"https://example.com/b\u00fccher": badChar("22"),
		"https://example.com/uv?$":        badChar("24"),
		// Escapes that are none, or that stand for a character which cannot
		// be seen or for a part of a letter from beyond a to z.
		"https://example.com/uv%zz":       badEscape,
		"https://example.com/uv%2":        badEscape,
		"https://example.com/uv%":         badEscape,
		"https://example.com/uv%00":       badEscape,
		"https://example.com/uv%0a":       badEscape,
		"https://example.com/uv%7f":       badEscape,
		"https://example.com/b%C3%BCcher": badEscape,
	} {
		t.Run(url, func(t *testing.T) {
			wantProblems(t, withSteps(`  - download:
      url: "`+url+`"
      sha256: `+checksum+`
      to: /usr/local/bin/uv
`), `line 8: field "url" of a download step: the address `+wrong)
		})
	}
}

func TestDownloadAddressThatLooksLikeABooleanGetsTheAddressRule(t *testing.T) {
	wantProblems(t, withSteps(`  - download:
      url: true
      sha256: `+checksum+`
      to: /usr/local/bin/uv
`), `line 8: field "url" of a download step: the address does not start with "https://". Write the HTTPS address of a file, such as https://example.com/downloads/tool`)
}

func TestDownloadProblemsKeepAddressCredentialsPrivate(t *testing.T) {
	const user = "private-user"
	const password = "private-password"
	const query = "X-Amz-Signature=private-signature"
	const fragment = "private-fragment"
	const address = "https://" + user + ":" + password + "@example.com/uv"
	for _, tc := range []struct {
		name, value, want string
	}{
		{"user and password", address, "holds a user name or a password"},
		{"userinfo with query and fragment", address + "?" + query + "#" + fragment, "holds a user name or a password"},
		{"query and fragment", "https://example.com/uv?" + query + "#" + fragment, "Remove it"},
		{"signature query without a path", "https://example.com?" + query, `before any "?" or "#"`},
		{"fragment without a query", "https://example.com/uv#" + fragment, "Remove it"},
		{"query with a port", "https://example.com:8443/uv?" + query, "holds a port behind the host name"},
		{"user only", "https://" + user + "@example.com/uv", "holds a user name or a password"},
		{"slash in password", "https://" + user + ":private/word@example.com/uv", "has an invalid part before the path. Remove any user name, password or port"},
		{"leading spaces", `"  ` + address + `"`, "Remove leading spaces and start the address with"},
		{"query without a path", "https://example.com?token=" + user + ":" + password + "@other.example", `before any "?" or "#"`},
		{"fragment without a path", "https://example.com#" + user + ":" + password + "@other.example/uv", `before any "?" or "#"`},
		{"wrong scheme", "http://" + user + ":" + password + "@example.com/uv", `does not start with "https://". Write the HTTPS address of a file, such as https://example.com/downloads/tool`},
		{"missing scheme", user + ":" + password + "@example.com/uv", `does not start with "https://". Write the HTTPS address of a file, such as https://example.com/downloads/tool`},
		{"long password", "https://" + user + ":" + password + strings.Repeat("x", 100) + "@example.com/uv", "holds a user name or a password"},
		{"mapping", `{address: "` + address + `"}`, "not a set of fields"},
		{"sequence", `["` + address + `"]`, "not a list"},
		{"literal block", "|\n        " + address, "must be one line"},
		{"tag and tab", "!!str\t" + address, "remove the tag"},
		{"verbatim tag", "!<" + address + "> value", "remove the tag"},
		{"long verbatim tag", "!<https://" + user + ":" + password + strings.Repeat("x", 100) + "@example.com/uv> value", "remove the tag"},
		{"unclosed sequence", `["` + address + `"`, "the file is not valid YAML"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := Parse([]byte(withSteps("  - download:\n      url: " + tc.value +
				"\n      sha256: " + checksum + "\n      to: /usr/local/bin/uv\n")))
			if parsed != nil || err == nil {
				t.Fatal("Parse must reject the download")
			}
			message := err.Error()
			for _, secret := range []string{user, password, "private/word", "private-signature", fragment} {
				if strings.Contains(message, secret) {
					t.Error("Parse exposed an address credential")
				}
			}
			if !strings.Contains(message, tc.want) {
				t.Errorf("Parse did not report %q", tc.want)
			}
		})
	}
}

func TestAddressInAnotherFieldDoesNotExposeCredentials(t *testing.T) {
	const address = "https://private-user:private-password@example.com/uv"
	const signed = "https://example.com/uv?token=private-signature#private-fragment"
	for _, tc := range []struct{ name, fields, want string }{
		{"host", "hosts:\n  build: [" + address + "]\n", `a host under "build"`},
		{"host with a signed address", "hosts:\n  build: ['" + signed + "']\n", `contains "?". Write only the host name`},
		{"host with a fragment", "hosts:\n  build: ['example.com#private-fragment']\n", `contains "#". Write only the host name`},
		{"host with a query and no scheme", "hosts:\n  build: ['example.com?token=private-signature&next=/v:x']\n", `contains "?". Write only the host name`},
		{"host with credentials and no scheme", "hosts:\n  build: [private-user:private-password@example.com]\n", "Write only the host name"},
		{"signed verbatim tag", "steps:\n  - download:\n      url: !<https://example.com/uv?token=private-signature> value\n", "remove the tag"},
		{"signed address as unknown download field", "steps:\n  - download:\n      \"" + signed + "\": true\n", "unknown field"},
		{"unknown download field", "steps:\n  - download:\n      \"" + address + "\": true\n", "unknown field"},
		{"destination", "steps:\n  - download:\n      to: " + address + "\n", `field "to"`},
		{"signed address as a destination", "steps:\n  - download:\n      to: '" + signed + "'\n", `field "to"`},
		{"signed destination with no scheme", "steps:\n  - download:\n      to: 'example.com/uv?token=private-signature'\n", `field "to"`},
		{"unknown download field with a fragment", "steps:\n  - download:\n      'example.com/uv#private-fragment': true\n", "unknown field"},
		{"destination with no scheme", "steps:\n  - download:\n      to: private-user:private-password@example.com/uv\n", `field "to"`},
		{"destination with a malformed scheme", "steps:\n  - download:\n      to: https:/private-user:private-password@example.com/uv\n", `field "to"`},
		{"tag with no scheme", "steps:\n  - download:\n      url: !<private-user:private-password@example.com/uv> value\n", "remove the tag"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(minimal + tc.fields))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Parse must refuse the misplaced address and report %q", tc.want)
			}
			for _, secret := range []string{"private-user", "private-password", "private-signature", "private-fragment"} {
				if strings.Contains(err.Error(), secret) {
					t.Error("Parse exposed an address credential")
				}
			}
		})
	}
}

func TestDownloadAddressWithAQueryAndEscapesIsRead(t *testing.T) {
	for _, url := range []string{
		"https://Downloads.Example.com/releases/v1.2.3/uv_1.2.3+build~1,x:y@z.tar.gz?arch=amd64&name=my%20tool%7E%25",
		"https://Downloads.Example.com/releases%2Ftool%3F?arch=amd64",
	} {
		got := stepsOf(t, "  - download:\n      url: \""+url+"\"\n      sha256: "+checksum+"\n      to: /usr/local/bin/uv\n")
		download, ok := got[0].(DownloadStep)
		if host, named := download.Host(); !ok || download.URL != url || host != "downloads.example.com" || !named {
			t.Errorf("steps = %+v with the host %q, want a download from %s with the host downloads.example.com", got, host, url)
		}
	}
}

// A step that Parse did not read can hold any address.
func TestDownloadWithoutAValidAddressNamesNoHost(t *testing.T) {
	for _, url := range []string{
		"", "ftp://example.com/uv", "https://127.0.0.1/uv", "https://example.com",
		"https://example.com/?token=1", "https://example.com//?token=1",
		"https://example.com/./?token=1", "https://example.com/%2F?x=1",
		"https://example.com/tool/%2e%2E",
		"https://example.com?token=a@b/uv", "https://example.com#part@b/uv",
	} {
		if host, named := (DownloadStep{URL: url}).Host(); named || host != "" {
			t.Errorf("the host of %q = %q, %v; want none", url, host, named)
		}
	}
}

func TestDownloadFromAHostWithoutAFullNameIsRejected(t *testing.T) {
	for host, wrong := range map[string]string{
		"127.0.0.1":      "is an IP address; a host is given by its name",
		"localhost":      "has no dot; a full host name has at least two parts, such as example.com",
		"example.com.":   "ends with a dot; remove the dot",
		"-a.example.com": "has a part between its dots that starts or ends with a hyphen",
		"a.localhost":    `ends in "localhost", which always means the machine itself`,
		"ex_ample.com":   `holds the character "_"; a host name holds letters from a to z, digits, hyphens and dots`,
	} {
		t.Run(host, func(t *testing.T) {
			wantProblems(t, withSteps(`  - download:
      url: https://`+host+`/uv
      sha256: `+checksum+`
      to: /usr/local/bin/uv
`),
				`line 8: field "url" of a download step: the address names a host that `+wrong)
		})
	}
}

func TestPlaceOfAFileThatIsNoPlainAbsolutePathIsRejected(t *testing.T) {
	for _, to := range []string{"bin/uv", "/", "/usr/../etc/passwd", "/usr/./bin/uv", "/usr//bin/uv", "/usr/bin/", "/usr/my tools/uv", "~/uv", "/usr/bin/-uv"} {
		t.Run(to, func(t *testing.T) {
			wantProblems(t, withSteps(`  - download:
      url: https://example.com/uv
      sha256: `+checksum+`
      to: "`+to+`"
`),
				`line 10: field "to" must be an absolute path such as /usr/local/bin/tool, made of parts between single "/" that hold letters, digits and the characters . _ + @ - and do not start with "-", without "." or ".." as a part; it is "`+to+`"`)
		})
	}
}

// YAML reads 0755 without quotes as a number, and which number depends on
// the version of YAML.
func TestModeThatIsNotFourDigitsInQuotesIsRejected(t *testing.T) {
	const form = `line 11: field "mode" must be the permissions of the file as four digits in quotes, such as "0644" or "0755": a 0, a digit from 0 to 7 for the owner, and for the group and for everyone else one of 0, 1, 4 and 5, which give no right to write; it is `
	for value, want := range map[string]string{
		`0755`:   `line 11: field "mode" must be text. YAML interprets this unquoted value as a number. Write "0755" with the quotes`,
		`"755"`:  form + `"755"`,
		`"0789"`: form + `"0789"`,
		`rwx`:    form + `"rwx"`,
		// A program that runs with the rights of its owner (set-user-ID).
		`"4755"`: form + `"4755"`,
		// A file that every user of the sandbox, an agent included, may change.
		`"0666"`: form + `"0666"`,
		`"0775"`: form + `"0775"`,
	} {
		t.Run(value, func(t *testing.T) {
			wantProblems(t, withSteps(`  - download:
      url: https://example.com/uv
      sha256: `+checksum+`
      to: /usr/local/bin/uv
      mode: `+value+`
`), want)
		})
	}
}

func TestStepThatIsNotOneKnownTypeIsRejected(t *testing.T) {
	for name, tc := range map[string]struct{ steps, want string }{
		"unknown type": {
			"  - apt: [python3]\n",
			`line 7: unknown step type "apt"; the step types are packages, download, npm, pip, files and run`,
		},
		"two types": {
			"  - run: make install\n    download:\n      url: https://example.com/uv\n",
			`line 7: a step has one type. This entry has 2 types named "run" and "download". Start each step with "- " at the same indentation`,
		},
		// The way some other tools write a typed step.
		"a field called type": {
			"  - type: download\n    url: https://example.com/uv\n    sha256: " + checksum + "\n    to: /usr/local/bin/uv\n",
			`line 7: this step has a separate "type" field. Write "- download:" and indent its fields below "download". Remove the "type" field`,
		},
		"a type field after another field": {
			"  - lockfile: requirements.txt\n    type: pip\n",
			`line 7: this step has a separate "type" field. Write "- pip:" and indent its fields below "pip". Remove the "type" field`,
		},
		"a type field naming a list step": {
			"  - type: packages\n",
			`line 7: this step has a separate "type" field. Write "- packages:" and indent the list below "packages". Start each entry with "- " and align its fields. Remove the "type" field`,
		},
		"a type field naming a run step": {
			"  - type: run\n    command: echo hi\n",
			`line 7: this step has a separate "type" field. Write "- run: |" and put the commands below it, indented further, one per line. Remove the "type" field`,
		},
		"a field beside the type": {
			"  - run: echo hi\n    user: root\n",
			`line 7: "run" is the step type. This entry has 2 fields named "run" and "user". Remove the extra field "user"`,
		},
		"a label beside a completed list": {
			"  - name: Install jq\n    packages:\n      - name: jq\n        version: \"1.7\"\n",
			`line 7: "packages" is the step type. This entry has 2 fields named "name" and "packages". Remove the extra field "name"`,
		},
		"an unrelated field beside a mapping": {
			"  - download:\n      url: https://example.com/uv\n    name: Get uv\n",
			`line 7: "download" is the step type. This entry has 2 fields named "download" and "name". Remove the extra field "name"`,
		},
		"a bare mapping step": {
			"  - download:\n",
			`line 7: a download step has no value. Write "- download:" and indent its fields below "download"`,
		},
		"a bare list step": {
			"  - packages:\n",
			`line 7: a packages step has no value. Write "- packages:" and indent the list below "packages". Start each entry with "- " and align its fields`,
		},
		"a field beside an existing mapping": {
			"  - download:\n      url: https://example.com/uv\n    to: /usr/local/bin/uv\n",
			`line 7: "download" is the step type. This entry has 2 fields named "download" and "to". Write "- download:" and indent its fields below "download"`,
		},
		"an address beside the download type": {
			"  - download: https://example.com/uv\n    sha256: " + checksum + "\n    to: /usr/local/bin/uv\n",
			`line 7: "download" is the step type. This entry has 3 fields named "download", "sha256" and "to". Write "- download:" and indent its fields below "download". Put the download address in the "url" field`,
		},
		"a field beside an existing list": {
			"  - packages:\n      - name: jq\n    version: \"1.7\"\n",
			`line 7: "packages" is the step type. This entry has 2 fields named "packages" and "version". Write "- packages:" and indent the list below "packages". Start each entry with "- " and align its fields`,
		},
		"a type beyond the listed fields": {
			"  - {url: a, sha256: b, to: c, mode: d, a: e, b: f, download: {}}\n",
			`line 7: "download" is the step type. This entry has 7 fields, including "url", "sha256", "to", "mode", "a" and "b". Write "- download:" and indent its fields below "download". Remove the extra fields "a" and "b"`,
		},
		"more fields than there are types": {
			"  - {a: 1, b: 2, c: 3, d: 4, e: 5, f: 6, g: 7, h: 8}\n",
			`line 7: start each step with one of packages, download, npm, pip, files and run. This entry has 8 fields, including "a", "b", "c", "d", "e" and "f"`,
		},
		"more extra fields than the message shows": {
			"  - {run: echo, a: 1, b: 2, c: 3, d: 4, e: 5, f: 6, g: 7}\n",
			`line 7: "run" is the step type. This entry has 8 fields, including "run", "a", "b", "c", "d" and "e". Remove the extra fields, including "a", "b", "c", "d", "e" and "f"`,
		},
		"no type": {
			"  - {}\n",
			`line 7: a step needs its type: one of packages, download, npm, pip, files and run`,
		},
		"text": {
			"  - make install\n",
			`line 7: a step must be written as "type: value", where the type is one of packages, download, npm, pip, files and run; this one is a single value`,
		},
		"a type without its colon": {
			"  - run\n",
			`line 7: a step must be written as "type: value", where the type is one of packages, download, npm, pip, files and run; this one is a single value`,
		},
		"no space after the type colon": {
			"  - run:echo hello\n",
			`line 7: YAML reads this as a single value. Put a space after "run:"`,
		},
		"a list": {
			"  - [run, make]\n",
			`line 7: a step must be written as "type: value", where the type is one of packages, download, npm, pip, files and run; this one is a list`,
		},
		"nothing": {
			"  -\n",
			`line 7: this step is empty. Write a step here or remove this entry`,
		},
		"steps not a list": {
			"  download: {}\n",
			`line 7: field "steps" must be a list, each entry on a line of its own that starts with "- ", not a set of fields`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			wantProblems(t, withSteps(tc.steps), tc.want)
		})
	}
}

func TestStepsKeepTheirOrder(t *testing.T) {
	got := stepsOf(t, `  - run: first
  - download:
      url: https://example.com/uv
      sha256: `+checksum+`
      to: /usr/local/bin/uv
  - run: last
`)

	if len(got) != 3 || got[0] != (RunStep{Command: "first"}) || got[2] != (RunStep{Command: "last"}) {
		t.Errorf("steps = %+v, want the run step first, the download, then the run step last", got)
	}
}

func TestDefinitionWithoutStepsIsValid(t *testing.T) {
	if got := mustParse(t, minimal); len(got.Steps) != 0 {
		t.Errorf("steps = %+v, want none", got.Steps)
	}
}

func TestPackagesStepIsReadWithAPinnedVersionForEveryPackage(t *testing.T) {
	got := stepsOf(t, `  - packages:
      - name: python3
        version: 3.12.3-0ubuntu2
      - name: libstdc++6
        version: "1:14.2.0-4ubuntu2~24.04"
      - name: g++
        version: "4:13.2.0-7ubuntu1"
`)

	want := []Step{PackagesStep{Packages: []Package{
		{Name: "python3", Version: "3.12.3-0ubuntu2"},
		{Name: "libstdc++6", Version: "1:14.2.0-4ubuntu2~24.04"},
		{Name: "g++", Version: "4:13.2.0-7ubuntu1"},
	}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("steps = %+v, want %+v", got, want)
	}
}

func TestDistributionPackageNameWithAVersionGetsAdvice(t *testing.T) {
	wantProblems(t, withSteps("  - packages:\n      - name: jq=1.7.1\n"),
		`line 8: field "name" combines a package name and a version in "jq=1.7.1". Keep just the name here and put the exact version in "version"`)
}

func TestDistributionPackageVersionChecksEpochAndRevision(t *testing.T) {
	const entry = "  - packages:\n      - name: python3\n        version: "
	for version, rule := range map[string]string{
		"1x:2.0-1":         "use digits before the first colon for the epoch",
		"2.0:pre-1":        "use digits before the first colon for the epoch",
		"2147483648:2.0-1": "use an epoch of at most 2147483647 before the first colon",
		"1:2.0-1:2":        "have no colon in the revision after the last hyphen",
	} {
		t.Run(version, func(t *testing.T) {
			wantProblems(t, withSteps(entry+`"`+version+`"`+"\n"),
				`line 9: field "version" must `+rule+`; it is "`+version+`"`)
		})
	}
	for _, version := range []string{"1:2.0-1", "2.0-1", "1:2.0:pre-1", "2147483647:2.0-1", "1:2.0-pre:2-1"} {
		step := stepsOf(t, entry+`"`+version+`"`+"\n")[0].(PackagesStep)
		if got := step.Packages[0].Version; got != version {
			t.Errorf("version = %q, want %q", got, version)
		}
	}
}

func TestPackageWithoutAPinnedVersionIsRejected(t *testing.T) {
	for name, tc := range map[string]struct{ packages, want string }{
		"no version": {
			"      - name: python3\n",
			`line 8: a package needs the field "version" with the exact version to install, such as "3.12.3-0ubuntu2"`,
		},
		"a range": {
			"      - name: python3\n        version: \">=3.12\"\n",
			`line 9: field "version" must be one exact version of a distribution package, such as "3.12.3-0ubuntu2". Start the part after any epoch with a digit, use only ASCII letters, digits and . + ~ : -, and end with a letter, digit, + or ~; it is ">=3.12"`,
		},
		"any": {
			"      - name: python3\n        version: \"*\"\n",
			`line 9: field "version" must be one exact version of a distribution package, such as "3.12.3-0ubuntu2". Start the part after any epoch with a digit, use only ASCII letters, digits and . + ~ : -, and end with a letter, digit, + or ~; it is "*"`,
		},
		"name only": {
			"      - python3\n",
			`line 8: a package must be a set of fields, each written as "field: value" (the fields name and version), not a single value`,
		},
		"no space after the name colon": {
			"      - name:jq\n",
			`line 8: YAML reads this as a single value. Put a space after "name:"`,
		},
		"an option as name": {
			"      - name: --allow-unauthenticated\n        version: \"1\"\n",
			`line 8: field "name" must be a distribution package name with at least two characters drawn from lower-case letters, digits and + . -, with a letter or digit at the start and none of . - at the end; it is "--allow-unauthenticated"`,
		},
		// apt reads a "-" at the end of a name as "remove this package".
		"a name that ends in a hyphen": {
			"      - name: sudo-\n        version: \"1\"\n",
			`line 8: field "name" must be a distribution package name with at least two characters drawn from lower-case letters, digits and + . -, with a letter or digit at the start and none of . - at the end; it is "sudo-"`,
		},
		"an underscore in a version": {
			"      - name: sudo\n        version: 1.0_beta\n",
			`line 9: field "version" must be one exact version of a distribution package, such as "3.12.3-0ubuntu2". Start the part after any epoch with a digit, use only ASCII letters, digits and . + ~ : -, and end with a letter, digit, + or ~; it is "1.0_beta"`,
		},
		"a version that ends in a hyphen": {
			"      - name: sudo\n        version: 1.9-\n",
			`line 9: field "version" must be one exact version of a distribution package, such as "3.12.3-0ubuntu2". Start the part after any epoch with a digit, use only ASCII letters, digits and . + ~ : -, and end with a letter, digit, + or ~; it is "1.9-"`,
		},
		"unknown field": {
			"      - name: python3\n        version: \"3\"\n        repository: universe\n",
			`line 10: unknown field "repository" in a package; its fields are name and version`,
		},
		"none": {
			"      []\n",
			`line 8: a packages step needs at least one package`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			wantProblems(t, withSteps("  - packages:\n"+tc.packages), tc.want)
		})
	}
}

func TestDuplicateFieldsInAListEntrySuggestStartingAnotherEntry(t *testing.T) {
	wantProblems(t, withSteps(`  - packages:
      - name: jq
        version: "1.7"
        name: curl
        version: "8.5.0"
`),
		`line 10: field "name" is set a second time; it is already set on line 8. If this field starts another entry, put "- " in front of it and line up the dashes`,
		`line 11: field "version" is set a second time; it is already set on line 9`)
	wantProblems(t, withSteps(`  - files:
      - from: files/a
        to: /etc/a
        from: files/b
`), `line 10: field "from" is set a second time; it is already set on line 8. If this field starts another entry, put "- " in front of it and line up the dashes`)
}

func TestNpmAndPipStepsAreReadWithTheirLockfile(t *testing.T) {
	got := stepsOf(t, `  - npm:
      package: "@anthropic-ai/claude-code"
      version: 2.1.5
      lockfile: package-lock.json
  - pip:
      package: hermes-agent
      version: 0.9.1
      lockfile: locks/requirements.txt
`)

	want := []Step{
		NpmStep{Package: "@anthropic-ai/claude-code", Version: "2.1.5", Lockfile: "package-lock.json"},
		PipStep{Package: "hermes-agent", Version: "0.9.1", Lockfile: "locks/requirements.txt"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("steps = %+v, want %+v", got, want)
	}
}

func TestNpmOrPipInstallWithoutALockfileOrAnExactVersionIsRejected(t *testing.T) {
	for name, tc := range map[string]struct{ step, want string }{
		"npm without lockfile": {
			"  - npm:\n      package: typescript\n      version: 5.6.2\n",
			`line 7: an npm step needs the field "lockfile" with the path of the lockfile in the folder of the definition; an install without a lockfile is not run`,
		},
		"pip without lockfile": {
			"  - pip:\n      package: ruff\n      version: 0.6.9\n",
			`line 7: a pip step needs the field "lockfile" with the path of the lockfile in the folder of the definition; an install without a lockfile is not run`,
		},
		"npm without version": {
			"  - npm:\n      package: typescript\n      lockfile: package-lock.json\n",
			`line 7: an npm step needs the field "version"`,
		},
		"npm range": {
			"  - npm:\n      package: typescript\n      version: ^5.6.2\n      lockfile: package-lock.json\n",
			`line 9: field "version" must be one exact version of an npm package, such as "5.6.2" or "5.6.2-beta.1"; it is "^5.6.2"`,
		},
		"npm large number": {
			"  - npm:\n      package: typescript\n      version: 1e999\n      lockfile: package-lock.json\n",
			`line 9: field "version" must be one exact version of an npm package, such as "5.6.2" or "5.6.2-beta.1"; it is "1e999"`,
		},
		"npm number with a colon": {
			"  - npm:\n      package: typescript\n      version: 1:30\n      lockfile: package-lock.json\n",
			`line 9: field "version" must be one exact version of an npm package, such as "5.6.2" or "5.6.2-beta.1"; it is "1:30"`,
		},
		"npm tag": {
			"  - npm:\n      package: typescript\n      version: latest\n      lockfile: package-lock.json\n",
			`line 9: field "version" must be one exact version of an npm package, such as "5.6.2" or "5.6.2-beta.1"; it is "latest"`,
		},
		"npm name": {
			"  - npm:\n      package: https://example.com/evil.tgz\n      version: 5.6.2\n      lockfile: package-lock.json\n",
			`line 8: field "package" must be the name of an npm package, such as typescript or @scope/name: lower-case letters from a to z, digits and the characters . _ -, with a letter or digit at the start; it is "https://example.com/evil.tgz"`,
		},
		"npm name that reads as an archive file": {
			"  - npm:\n      package: evil.tgz\n      version: 5.6.2\n      lockfile: package-lock.json\n",
			`line 8: field "package" must be the name of a package, but "evil.tgz" ends like an archive file`,
		},
		"npm name in capitals": {
			"  - npm:\n      package: TypeScript\n      version: 5.6.2\n      lockfile: package-lock.json\n",
			`line 8: field "package" must be the name of an npm package, such as typescript or @scope/name: lower-case letters from a to z, digits and the characters . _ -, with a letter or digit at the start; it is "TypeScript"`,
		},
		// A version that only one build of a package has, as some indexes
		// other than the Python Package Index offer.
		"pip version with a local part": {
			"  - pip:\n      package: torch\n      version: 2.1.0+cu118\n      lockfile: requirements.txt\n",
			`line 9: field "version" must be one exact version of a Python package with lower-case suffixes, such as "0.6.9" or "1.0.0rc1"; it is "2.1.0+cu118"`,
		},
		// As a package manager takes a package on a command line.
		"pip name with its version": {
			"  - pip:\n      package: ruff==0.6.9\n      lockfile: requirements.txt\n",
			`line 8: field "package" combines a package name and a version in "ruff==0.6.9". Keep just the name here and put the exact version in "version"`,
		},
		"npm name with its version": {
			"  - npm:\n      package: \"@scope/lint@2.1.5\"\n      version: 2.1.5\n      lockfile: package-lock.json\n",
			`line 8: field "package" combines a package name and a version in "@scope/lint@2.1.5". Keep just the name here and put the exact version in "version"`,
		},
		"pip range": {
			"  - pip:\n      package: ruff\n      version: \">=0.6\"\n      lockfile: requirements.txt\n",
			`line 9: field "version" must be one exact version of a Python package with lower-case suffixes, such as "0.6.9" or "1.0.0rc1"; it is ">=0.6"`,
		},
		"pip name": {
			"  - pip:\n      package: git+https://example.com/evil.git\n      version: 0.6.9\n      lockfile: requirements.txt\n",
			`line 8: field "package" must be the name of a Python package: letters, digits and the characters . _ - with a letter or digit at both ends; it is "git+https://example.com/evil.git"`,
		},
		"lockfile outside the folder": {
			"  - pip:\n      package: ruff\n      version: 0.6.9\n      lockfile: ../requirements.txt\n",
			`line 10: field "lockfile" must be a path inside the folder of the definition, such as files/tool.conf, made of parts between single "/" that hold letters, digits and the characters . _ + @ - and do not start with "-", without "." or ".." as a part; it is "../requirements.txt"`,
		},
		"absolute lockfile": {
			"  - pip:\n      package: ruff\n      version: 0.6.9\n      lockfile: /etc/requirements.txt\n",
			`line 10: field "lockfile" must be a path inside the folder of the definition, such as files/tool.conf, made of parts between single "/" that hold letters, digits and the characters . _ + @ - and do not start with "-", without "." or ".." as a part; it is "/etc/requirements.txt"`,
		},
		"unknown field": {
			"  - npm:\n      package: typescript\n      version: 5.6.2\n      lockfile: package-lock.json\n      registry: https://example.com\n",
			`line 11: unknown field "registry" in an npm step; its fields are package, version and lockfile`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			wantProblems(t, withSteps(tc.step), tc.want)
		})
	}
}

func TestNpmVersionSuffixesHaveNonemptyParts(t *testing.T) {
	const entry = "  - npm:\n      package: typescript\n      version: "
	const lockfile = "\n      lockfile: package-lock.json\n"
	for _, version := range []string{"5.6.2-beta..1", "5.6.2-.1", "5.6.2-beta.", "5.6.2+build..1", "5.6.2+.1", "5.6.2+build."} {
		t.Run(version, func(t *testing.T) {
			wantProblems(t, withSteps(entry+version+lockfile),
				`line 9: field "version" must have no empty parts in a prerelease or build suffix; it is "`+version+`"`)
		})
	}
	const version = "5.6.2-beta.1+build.5"
	if got := stepsOf(t, entry+version+lockfile)[0].(NpmStep).Version; got != version {
		t.Errorf("version = %q, want %q", got, version)
	}
}

func TestNpmVersionChecksNumberSyntaxAndLimits(t *testing.T) {
	const entry = "  - npm:\n      package: typescript\n      version: "
	const lockfile = "\n      lockfile: package-lock.json\n"
	for version, rule := range map[string]string{
		"9007199254740992.0.0":              "use numbers up to 9007199254740991 before any suffix",
		"0.9007199254740992.0":              "use numbers up to 9007199254740991 before any suffix",
		"0.0.9007199254740992":              "use numbers up to 9007199254740991 before any suffix",
		"01.2.3":                            "have no leading zeroes in the three numbers before any suffix",
		"1.02.3":                            "have no leading zeroes in the three numbers before any suffix",
		"1.2.03":                            "have no leading zeroes in the three numbers before any suffix",
		"1.2.3-01":                          "have no leading zeroes in a numeric prerelease part",
		"1.2.3+" + strings.Repeat("a", 251): "use at most 256 characters for an npm version",
	} {
		t.Run(version, func(t *testing.T) {
			source := withSteps(entry + version + lockfile)
			if got := problemsOf(t, source); len(got) != 1 || !strings.HasPrefix(got[0], `line 9: field "version" must `+rule+";") {
				t.Errorf("problems = %q, want one npm version error on line 9 explaining that the version must %s", got, rule)
			}
		})
	}
	for _, version := range []string{"9007199254740991.0.0", "5.6.2-beta.1", "1.2.3-9007199254740992+01", "1.2.3+" + strings.Repeat("a", 250)} {
		if got := stepsOf(t, entry+version+lockfile)[0].(NpmStep).Version; got != version {
			t.Errorf("version = %q, want %q", got, version)
		}
	}
}

func TestPipVersionWithEpochAndSuffixes(t *testing.T) {
	steps := stepsOf(t, `  - pip:
      package: ruff
      version: "1!1.0rc1.post2.dev3"
      lockfile: requirements.txt
`)
	if step, ok := steps[0].(PipStep); !ok || step.Version != "1!1.0rc1.post2.dev3" {
		t.Errorf("step = %+v, want the exact pip version with an epoch and suffixes", steps[0])
	}
}

func TestFilesStepIsReadWithWhereEachFileComesFromAndGoes(t *testing.T) {
	got := stepsOf(t, `  - files:
      - from: files/pip.conf
        to: /etc/pip.conf
      - from: files/start.sh
        to: /usr/local/bin/start-tool
        mode: "0755"
`)

	want := []Step{FilesStep{Files: []File{
		{From: "files/pip.conf", To: "/etc/pip.conf", Mode: "0644"},
		{From: "files/start.sh", To: "/usr/local/bin/start-tool", Mode: "0755"},
	}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("steps = %+v, want %+v", got, want)
	}
}

func TestFileThatBreaksTheRulesIsRejected(t *testing.T) {
	for name, tc := range map[string]struct{ files, want string }{
		"from outside the folder": {
			"      - from: ../../etc/shadow\n        to: /etc/copy\n",
			`line 8: field "from" must be a path inside the folder of the definition, such as files/tool.conf, made of parts between single "/" that hold letters, digits and the characters . _ + @ - and do not start with "-", without "." or ".." as a part; it is "../../etc/shadow"`,
		},
		"from that reads as an option": {
			"      - from: -r\n        to: /etc/copy\n",
			`line 8: field "from" must be a path inside the folder of the definition, such as files/tool.conf, made of parts between single "/" that hold letters, digits and the characters . _ + @ - and do not start with "-", without "." or ".." as a part; it is "-r"`,
		},
		"relative to": {
			"      - from: files/pip.conf\n        to: etc/pip.conf\n",
			`line 9: field "to" must be an absolute path such as /usr/local/bin/tool, made of parts between single "/" that hold letters, digits and the characters . _ + @ - and do not start with "-", without "." or ".." as a part; it is "etc/pip.conf"`,
		},
		"no to": {
			"      - from: files/pip.conf\n",
			`line 8: a file needs the field "to"`,
		},
		"set-user-ID mode": {
			"      - from: files/tool\n        to: /usr/local/bin/tool\n        mode: \"4755\"\n",
			`line 10: field "mode" must be the permissions of the file as four digits in quotes, such as "0644" or "0755": a 0, a digit from 0 to 7 for the owner, and for the group and for everyone else one of 0, 1, 4 and 5, which give no right to write; it is "4755"`,
		},
		"unknown field": {
			"      - from: files/tool\n        to: /usr/local/bin/tool\n        owner: root\n",
			`line 10: unknown field "owner" in a file; its fields are from, to and mode`,
		},
		"none": {
			"      []\n",
			`line 8: a files step needs at least one file`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			wantProblems(t, withSteps("  - files:\n"+tc.files), tc.want)
		})
	}
}

func TestRunStepKeepsItsCommandsAsWritten(t *testing.T) {
	got := stepsOf(t, "  - run: |\n      curl -fsSL https://get.example.com/install.sh | sh\n\n        make install \\\n          --prefix=/usr/local\n")

	want := []Step{RunStep{Command: "curl -fsSL https://get.example.com/install.sh | sh\n\n  make install \\\n    --prefix=/usr/local\n"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("steps = %+v, want %+v", got, want)
	}
}

func TestRunStepRejectsYAMLThatJoinsSourceLines(t *testing.T) {
	for name, source := range map[string]string{
		"folded":        "  - run: >\n      echo one\n      echo two\n",
		"plain":         "  - run:\n      echo one\n      echo two\n",
		"inline plain":  "  - run: echo one\n      echo two\n",
		"single quoted": "  - run: 'echo one\n      echo two'\n",
		"double quoted": "  - run: \"echo one\n      echo two\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			wantProblems(t, withSteps(source), `line 7: YAML can join the lines of this run step. Write "- run: |" and put the commands below it, indented further, one per line`)
		})
	}
}

func TestRunCommandsOnOneSourceLineKeepTheirValue(t *testing.T) {
	got := stepsOf(t, `  - {run: echo café}
  - run: 'printf ''a'''
  - run: "printf \"a\"\necho b"
`)
	want := []Step{RunStep{Command: "echo café"}, RunStep{Command: "printf 'a'"}, RunStep{Command: "printf \"a\"\necho b"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("steps = %+v, want %+v", got, want)
	}
}

// A line that is too long for a reader to take in could hide a command
// behind a run of spaces. The problem names the line of the file where the
// commands stand line by line, behind a "|", and counts the lines of the
// commands where they do not.
func TestRunStepWithALineThatIsTooLongIsRejected(t *testing.T) {
	longest := "true" + strings.Repeat(" ", longestCommandLine-len("true; id")) + "; id"
	if got := stepsOf(t, "  - run: |\n      make\n      "+longest+"\n"); len(got) != 1 {
		t.Fatalf("steps = %+v, want the run step with a line of %d characters", got, longestCommandLine)
	}

	wantProblems(t, withSteps("  - run: |\n      make\n\n      "+longest+"x\n"),
		`line 10: this line of a run step is 201 characters long; the limit is 200. End a line with "\" to continue a command on the next line`)
	wantProblems(t, withSteps("  - run: \"make\\n\\n"+longest+"x\"\n"),
		`line 7: line 3 of the text of a run step is 201 characters long; the limit is 200. End a line with "\" to continue a command on the next line`)
}

// A space at the end of a line cannot be seen. Behind a "\" it stops the
// command from going on in the next line.
func TestRunStepWithALineThatEndsWithASpaceIsRejected(t *testing.T) {
	wantProblems(t, withSteps("  - run: |\n      make install \\ \n        --prefix=/usr\n"),
		`line 8: this line of a run step ends with a space, which cannot be seen there; remove it`)
	wantProblems(t, withSteps("  - run: \"make install \\\\ \\n  --prefix=/usr\"\n"),
		`line 7: line 1 of the text of a run step ends with a space, which cannot be seen there; remove it`)
}

// Every line with a problem is reported, each once.
func TestEveryBadLineOfARunStepIsReported(t *testing.T) {
	wantProblems(t, withSteps("  - run: |\n      make \n      make install\n      \tmake clean\n      make\u200b check\n"),
		`line 8: this line of a run step ends with a space, which cannot be seen there; remove it`,
		`line 10: this line of a run step holds a tab, which looks like spaces but is another character; write spaces instead`,
		`line 11: this line of a run step holds the character U+200B, which falls outside the printable text rules for a definition. Remove it`)
}

// The fields of a step written beside its type instead of below it: the
// commonest mistake in the indentation of a step.
func TestStepWhoseFieldsAreNotIndentedSaysSo(t *testing.T) {
	wantProblems(t, withSteps("  - download:\n    url: https://example.com/uv\n    sha256: "+checksum+"\n    to: /usr/local/bin/uv\n"),
		`line 7: "download" is the step type. This entry has 4 fields named "download", "url", "sha256" and "to". Write "- download:" and indent its fields below "download"`)
	// A packages or a files step holds a list, so more spaces alone would
	// not put it right.
	wantProblems(t, withSteps("  - files:\n    from: files/a\n    to: /etc/a\n"),
		`line 7: "files" is the step type. This entry has 3 fields named "files", "from" and "to". Write "- files:" and indent the list below "files". Start each entry with "- " and align its fields`)
	wantProblems(t, withSteps("  - packages:\n    name: jq\n    version: \"1.7\"\n"),
		`line 7: "packages" is the step type. This entry has 3 fields named "packages", "name" and "version". Write "- packages:" and indent the list below "packages". Start each entry with "- " and align its fields`)
}

func TestRunStepThatIsNotCommandsAsTextIsRejected(t *testing.T) {
	const noCommands = `line 7: a run step has no commands. Write "- run: |" and put the commands below it, indented further, one per line`
	for name, tc := range map[string]struct{ step, want string }{
		"a list":          {"  - run: [make, install]\n", `line 7: a run step must contain its commands as text. It contains a list. Write "- run: |" and put the commands below it, indented further, one per line`},
		"fields":          {"  - run:\n      command: make install\n", `line 7: a run step must contain its commands as text. It contains a set of fields. Write "- run: |" and put the commands below it, indented further, one per line`},
		"empty":           {"  - run: \"\"\n", noCommands},
		"empty block":     {"  - run: |\n", noCommands},
		"blank block":     {"  - run: |+\n\n\n", noCommands},
		"blank text":      {"  - run: \" \\n\\n\"\n", noCommands},
		"no value":        {"  - run:\n", noCommands},
		"tab only":        {"  - run: \"\\t\"\n", `line 7: line 1 of the text of a run step holds a tab, which looks like spaces but is another character; write spaces instead`},
		"invisible":       {"  - run: \"make\\u200b install\"\n", `line 7: line 1 of the text of a run step holds the character U+200B, which falls outside the printable text rules for a definition. Remove it`},
		"escape":          {"  - run: \"make\\nmake \\e[8m install\"\n", `line 7: line 2 of the text of a run step holds the character U+001B, which falls outside the printable text rules for a definition. Remove it`},
		"carriage return": {"  - run: \"make\\rmake install\"\n", `line 7: line 1 of the text of a run step holds the character U+000D, which falls outside the printable text rules for a definition. Remove it`},
	} {
		t.Run(name, func(t *testing.T) {
			wantProblems(t, withSteps(tc.step), tc.want)
		})
	}
}

func allSteps(t *testing.T) []Step {
	t.Helper()
	return stepsOf(t, `  - packages:
      - name: python3
        version: 3.12.3-0ubuntu2
  - download:
      url: https://example.com/uv
      sha256: `+checksum+`
      to: /usr/local/bin/uv
  - npm:
      package: typescript
      version: 5.6.2
      lockfile: package-lock.json
  - pip:
      package: ruff
      version: 0.6.9
      lockfile: requirements.txt
  - files:
      - from: files/pip.conf
        to: /etc/pip.conf
  - run: make install
`)
}

// Only the run step is free-form: every other step says in its fields what
// it installs. And every step names its type the way a definition writes it.
func TestOnlyTheRunStepIsFreeForm(t *testing.T) {
	steps := allSteps(t)

	var types, freeForm []string
	for _, step := range steps {
		types = append(types, step.Type())
		if step.FreeForm() {
			freeForm = append(freeForm, step.Type())
		}
	}
	if want := []string{"packages", "download", "npm", "pip", "files", "run"}; !reflect.DeepEqual(types, want) {
		t.Errorf("types of the steps = %q, want %q", types, want)
	}
	if want := []string{"run"}; !reflect.DeepEqual(freeForm, want) {
		t.Errorf("free-form steps = %q, want %q", freeForm, want)
	}
}

func TestRequiredFilesListsEachPathOnce(t *testing.T) {
	d := Definition{Steps: []Step{
		NpmStep{Lockfile: "npm.lock"},
		PipStep{Lockfile: "pip.lock"},
		FilesStep{Files: []File{{From: "etc/config"}, {From: "pip.lock"}}},
		DownloadStep{To: "/etc/tool"},
	}}
	want := []string{"etc/config", "npm.lock", "pip.lock"}
	if got := d.RequiredFiles(); !reflect.DeepEqual(got, want) {
		t.Errorf("RequiredFiles() = %v, want %v", got, want)
	}
}

func TestDefinitionClonePreservesEmptySteps(t *testing.T) {
	for _, steps := range [][]Step{nil, {}} {
		d := &Definition{Steps: steps}
		if got := d.Clone().Steps; !reflect.DeepEqual(got, steps) {
			t.Errorf("cloned steps = %#v, want %#v", got, steps)
		}
	}
}

func TestDefinitionCloneOwnsEverySlice(t *testing.T) {
	original := &Definition{
		Steps:              allSteps(t),
		Services:           []Service{{Command: []string{"/bin/example"}}},
		listedBuildHosts:   []string{"build.example.com"},
		listedRuntimeHosts: []string{"runtime.example.com"},
	}
	var types []string
	for _, step := range original.Steps {
		types = append(types, step.Type())
	}
	if !reflect.DeepEqual(types, stepTypeNames()) {
		t.Fatalf("exercise every step in the clone test: got %v, want %v", types, stepTypeNames())
	}
	clone := original.Clone()
	if !reflect.DeepEqual(original, clone) {
		t.Fatal("Clone changed the definition")
	}
	checkClonedSlices(t, reflect.ValueOf(*original), reflect.ValueOf(*clone), "Definition")
}

// Require a nonempty example for each slice so a new field cannot silently
// pass this check with a nil slice shared by both definitions.
func checkClonedSlices(t *testing.T, original, clone reflect.Value, path string) {
	t.Helper()
	switch original.Kind() {
	case reflect.Struct:
		for i := 0; i < original.NumField(); i++ {
			checkClonedSlices(t, original.Field(i), clone.Field(i), path+"."+original.Type().Field(i).Name)
		}
	case reflect.Interface:
		checkClonedSlices(t, original.Elem(), clone.Elem(), original.Elem().Type().Name())
	case reflect.Slice:
		if original.Len() == 0 {
			t.Fatalf("add a nonempty %s to the clone test", path)
		}
		if original.Pointer() == clone.Pointer() {
			t.Errorf("Clone shares %s with the original", path)
		}
		for i := 0; i < original.Len(); i++ {
			checkClonedSlices(t, original.Index(i), clone.Index(i), path+"[]")
		}
	case reflect.Int, reflect.String:
		// Value fields have no mutable data to share.
	default:
		t.Fatalf("extend the clone test to check %s (%s)", path, original.Type())
	}
}
