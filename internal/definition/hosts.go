package definition

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// BuildHosts returns the build-time hosts of the definition: the hosts that
// its steps may reach while they run in a build container, and no others.
// They are the hosts listed under "hosts.build" and the host of every
// download step, each once, in alphabetical order.
//
// A download step names its host in its address, so the definition need not
// list it again. No other step says which hosts it needs: a packages, npm,
// pip or run step reaches only what "hosts.build" lists.
func (d *Definition) BuildHosts() []string {
	hosts := slices.Clone(d.listedBuildHosts)
	for _, step := range d.Steps {
		if download, ok := step.(DownloadStep); ok {
			if host, named := download.Host(); named {
				hosts = append(hosts, host)
			}
		}
	}
	return sortedOnce(hosts)
}

// RuntimeHosts returns the runtime hosts of the definition: the hosts that
// are on the allow-list of a sandbox for as long as the component is
// installed in it. They are the hosts listed under "hosts.runtime", each
// once, in alphabetical order. The host of a download is not among them.
func (d *Definition) RuntimeHosts() []string {
	return sortedOnce(slices.Clone(d.listedRuntimeHosts))
}

// sortedOnce sorts hosts, a list that the caller made for it, and drops
// every repetition. It returns an empty list, not nil, for no hosts.
func sortedOnce(hosts []string) []string {
	if len(hosts) == 0 {
		return []string{}
	}
	slices.Sort(hosts)
	return slices.Compact(hosts)
}

var hostFields = []string{"build", "runtime"}

// hosts reads the "hosts" of a definition: the hosts listed for the build
// and those listed for the runtime, in lower case.
func (r *reader) hosts(node *yaml.Node) (build, runtime []string) {
	fields, ok := r.fields(node, field("hosts"), hostFields...)
	if !ok {
		return nil, nil
	}
	if value, set := r.optional(fields, "build"); set {
		build = r.hostList(value, "build")
	}
	if value, set := r.optional(fields, "runtime"); set {
		runtime = r.hostList(value, "runtime")
	}
	return build, runtime
}

// hostList reads the list of hosts under the field name.
func (r *reader) hostList(node *yaml.Node, name string) []string {
	entries, ok := r.list(node, field(name))
	if !ok {
		return nil
	}
	what := `a host under "` + name + `"`
	var hosts []string
	for _, entry := range entries {
		host := r.textWithForm(entry, what, func(value string) string {
			host, wrong := hostName(value)
			if wrong != "" {
				if separator := hostCredentialSeparator(value); separator != "" {
					r.problem(entry, "%s: %s contains %q. Write only the host name, such as api.example.com", what, omittedValue, separator)
				} else {
					r.problem(entry, "%s must be a full host name alone, such as api.example.com, but %s %s", what, quoted(value), wrong)
				}
			}
			return host
		})
		if host != "" {
			hosts = append(hosts, host)
		}
	}
	return hosts
}

// hostName returns name as the host name the rest of prompt-jail uses, in
// lower case. For a name that is not a full host name it returns what is
// wrong with it instead, as the end of the sentence "the name ...".
//
// A full host name has at least two labels of the letters a to z, digits
// and hyphens, of which the last starts with a letter. That rules out every
// way of writing an IP address, a name without a dot such as localhost, and
// a pattern such as *.example.com: the gateway allows hosts by name, one by
// one. Names under "localhost" are ruled out too, because they always mean
// the machine itself. What a name resolves to is not checked here.
func hostName(name string) (host, wrong string) {
	labels := strings.Split(name, ".")
	last := labels[len(labels)-1]
	_, addressErr := netip.ParseAddr(strings.Trim(name, "[]"))
	switch {
	case strings.Contains(name, "://"):
		return "", `is an address; write the host name without the part up to "://" and without a path`
	case addressErr == nil:
		return "", "is an IP address; a host is given by its name"
	case strings.Contains(name, "/"):
		return "", `holds a path; write the host name without the "/" and what follows it`
	case strings.Contains(name, ":"):
		return "", `holds a port; write the host name without the ":" and the number`
	case strings.Contains(name, "*"):
		return "", `is a pattern; name every host by its full name, without "*"`
	case strings.HasSuffix(name, "."):
		return "", "ends with a dot; remove the dot"
	case len(labels) < 2:
		return "", "has no dot; a full host name has at least two parts, such as example.com"
	case len(name) > 253:
		return "", "is longer than 253 characters"
	}
	for _, label := range labels {
		if wrong := wrongLabel(label); wrong != "" {
			return "", wrong
		}
	}
	// Lower case only now: the labels are ASCII, and no character from
	// beyond ASCII can turn into an ASCII letter.
	name, last = strings.ToLower(name), strings.ToLower(last)
	switch {
	case last[0] < 'a' || last[0] > 'z':
		return "", "ends in a part that starts with a digit, as an IP address does; a host is given by its name"
	case last == "localhost":
		return "", `ends in "localhost", which always means the machine itself`
	}
	return name, ""
}

// wrongLabel returns what is wrong with label, one part of a host name
// between its dots, or "" for a part of letters from a to z in either case,
// digits and hyphens.
func wrongLabel(label string) string {
	switch other := strings.TrimLeft(label, hostCharacters); {
	case label == "":
		return "starts with a dot or has two dots in a row"
	case other != "" && other[0] >= utf8.RuneSelf:
		return `holds a letter from beyond a to z; such a name is written in its ASCII form, which starts with "xn--"`
	case other != "":
		return fmt.Sprintf("holds the character %q; a host name holds letters from a to z, digits, hyphens and dots", other[:1])
	case strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-"):
		return "has a part between its dots that starts or ends with a hyphen"
	case len(label) > 63:
		return "has a part between its dots that is longer than 63 characters"
	}
	return ""
}

// hostCharacters are the characters of a part of a host name.
const hostCharacters = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-"
