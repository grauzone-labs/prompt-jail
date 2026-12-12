package credentialbroker

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf16"

	"github.com/grauzone-labs/prompt-jail/internal/gateway"
)

// ProviderKind identifies the URL rules for a connected Git provider.
type ProviderKind string

// Provider configures the destination the gateway can use a brokered secret for.
type Provider struct {
	ID           string       `json:"id"`
	Kind         ProviderKind `json:"kind"`
	Host         string       `json:"host"`
	Organisation string       `json:"organisation"`
}

const (
	github            ProviderKind = "github"
	githubEnterprise  ProviderKind = "github-enterprise"
	azureDevOps       ProviderKind = "azure-devops"
	azureHost                      = "dev.azure.com"
	legacyAzureSuffix              = ".visualstudio.com"
)

type scope struct {
	host, organisation string
}

type destination struct {
	scope
	repository        string
	operation         string
	query             string
	requestMediaType  string
	responseMediaType string
}

func (d destination) address() url.URL {
	return url.URL{Scheme: "https", Host: d.host, Path: d.repository}
}

func (p Provider) normalize() (Provider, error) {
	if !identifier(p.ID) {
		return Provider{}, errors.New("use a Git provider ID of 1–63 lower-case letters, digits or hyphens, starting and ending with a letter or digit")
	}
	host, err := gateway.NormalizeGitHost(p.Host)
	if err != nil {
		return Provider{}, err
	}
	p.Host = host
	if !asciiLabel(p.Organisation) {
		return Provider{}, errors.New("a Git provider needs a valid organisation")
	}
	p.Organisation = strings.ToLower(p.Organisation)
	if p.Kind != github && p.Kind != githubEnterprise && p.Kind != azureDevOps {
		return Provider{}, errors.New("unsupported Git provider kind. Use github, github-enterprise or azure-devops")
	}
	kind, legacyOrg := providerKind(host)
	if kind == "" {
		return Provider{}, errors.New("subdomains of github.com are unsupported as Git providers")
	}
	if p.Kind != kind {
		return Provider{}, errors.New("the Git provider kind for this host must be " + string(kind))
	}
	if legacyOrg != "" && legacyOrg != p.Organisation {
		return Provider{}, errors.New("the Git provider organisation must match the prefix of its visualstudio.com host")
	}
	return p, nil
}

func identifier(value string) bool {
	return asciiLabel(value) && value == strings.ToLower(value)
}

func asciiLabel(value string) bool {
	if value == "" || len(value) > 63 || value[0] == '-' || value[len(value)-1] == '-' {
		return false
	}
	for _, c := range value {
		if !asciiLetterOrDigit(c) && c != '-' {
			return false
		}
	}
	return true
}

func asciiLetterOrDigit(c rune) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
}

func githubRepositoryName(value string) bool {
	// GitHub allows 100 characters, plus the Git URL's optional .git suffix.
	name := strings.TrimSuffix(value, ".git")
	if name == "" || name == "." || name == ".." || len(name) > 100 {
		return false
	}
	for _, c := range value {
		if !asciiLetterOrDigit(c) && !strings.ContainsRune("._-", c) {
			return false
		}
	}
	return true
}

// Azure names allow spaces and punctuation inside a single path segment.
// Punctuation with URL or path semantics stays out of the rebuilt address.
func azureRepositorySegment(value string) bool {
	if value == "" || strings.TrimSpace(value) != value ||
		strings.HasPrefix(value, ".") || strings.HasPrefix(value, "_") || strings.HasSuffix(value, ".") {
		return false
	}
	units := 0
	for _, c := range value {
		if !unicode.IsLetter(c) && !unicode.IsNumber(c) && !unicode.IsMark(c) &&
			!strings.ContainsRune(" ._-'()&!", c) {
			return false
		}
		// Azure counts a supplementary character as two UTF-16 units.
		units += utf16.RuneLen(c)
		if units > 64 {
			return false
		}
	}
	return true
}

// parseDestination accepts only smart Git HTTP requests with an origin-form
// target. Each segment is decoded separately. The outbound URL is rebuilt
// from the accepted segments rather than forwarding the original target.
func parseDestination(r *http.Request) (destination, bool) {
	var d destination
	if r.URL.IsAbs() || r.URL.Host != "" || r.URL.ForceQuery {
		return d, false
	}
	path, ok := strings.CutPrefix(r.URL.EscapedPath(), "/git/")
	if !ok {
		return d, false
	}
	parts := strings.Split(path, "/")
	if strings.Contains(parts[0], "%") {
		return d, false
	}
	host, err := gateway.NormalizeGitHost(parts[0])
	if err != nil {
		return d, false
	}
	d.host = host
	if len(parts) < 4 || len(parts) > 7 {
		return d, false
	}
	for i := 1; i < len(parts); i++ {
		part, err := url.PathUnescape(parts[i])
		if err != nil || strings.ContainsAny(part, "/\\%") {
			return d, false
		}
		parts[i] = part
	}
	operation := parts[len(parts)-1]
	repoEnd := len(parts) - 1
	var responseMediaType, query string
	requestMediaType := "application/x-" + operation + "-request"
	switch {
	case r.Method == http.MethodGet && operation == "refs" && parts[repoEnd-1] == "info" &&
		(r.URL.RawQuery == "service=git-upload-pack" || r.URL.RawQuery == "service=git-receive-pack") && r.ContentLength == 0:
		operation = "info/refs"
		query = r.URL.RawQuery
		requestMediaType = ""
		responseMediaType = "application/x-" + strings.TrimPrefix(query, "service=") + "-advertisement"
		repoEnd--
	case r.Method == http.MethodPost && (operation == "git-upload-pack" || operation == "git-receive-pack") &&
		r.URL.RawQuery == "" && r.Header.Get("Content-Type") == requestMediaType:
		responseMediaType = "application/x-" + operation + "-result"
	default:
		return d, false
	}

	repository := parts[1:repoEnd]
	org, ok := repositoryOrganisation(host, repository)
	if !ok {
		return d, false
	}
	return destination{
		scope: scope{host, org}, repository: "/" + strings.Join(repository, "/"),
		operation: operation, query: query, requestMediaType: requestMediaType, responseMediaType: responseMediaType,
	}, true
}

// providerKind also returns the organisation encoded in a legacy Azure host.
func providerKind(host string) (kind ProviderKind, legacyOrg string) {
	switch {
	case host == "github.com":
		return github, ""
	case host == azureHost:
		return azureDevOps, ""
	case strings.HasSuffix(host, ".github.com"):
		return "", ""
	}
	if org, legacy := strings.CutSuffix(host, legacyAzureSuffix); legacy {
		return azureDevOps, org
	}
	return githubEnterprise, ""
}

func repositoryOrganisation(host string, repository []string) (string, bool) {
	if kind, legacyOrg := providerKind(host); kind == azureDevOps {
		return azureOrganisation(legacyOrg, repository)
	}
	if len(repository) != 2 || !asciiLabel(repository[0]) || !githubRepositoryName(repository[1]) {
		return "", false
	}
	return strings.ToLower(repository[0]), true
}

func azureOrganisation(legacyOrg string, repository []string) (string, bool) {
	org := legacyOrg
	if org == "" {
		if len(repository) < 3 {
			return "", false
		}
		org = repository[0]
		repository = repository[1:]
	} else if len(repository) >= 3 && repository[0] == "DefaultCollection" {
		repository = repository[1:]
	}
	if !asciiLabel(org) {
		return "", false
	}
	// The project segment is optional. The organisation is the first
	// segment on dev.azure.com and is in the host on visualstudio.com.
	if len(repository) == 3 && azureRepositorySegment(repository[0]) && !strings.ContainsRune(repository[0], '\'') {
		repository = repository[1:]
	}
	if len(repository) != 2 || repository[0] != "_git" || !azureRepositorySegment(repository[1]) {
		return "", false
	}
	return strings.ToLower(org), true
}
