package credentialbroker

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"unicode"

	"github.com/grauzone-labs/prompt-jail/internal/gateway"
)

// Provider configures the destination the gateway can use a brokered secret for.
type Provider struct {
	ID           string `json:"id"`
	Kind         string `json:"kind"`
	Host         string `json:"host"`
	Organisation string `json:"organisation"`
}

const (
	github           = "github"
	githubEnterprise = "github-enterprise"
	azureDevOps      = "azure-devops"
	azureHost        = "dev.azure.com"
	legacyAzureHost  = ".visualstudio.com"
)

type scope struct {
	host, organisation string
}

type destination struct {
	scope
	repository string
	operation  string
	query      string
	mediaType  string
}

func (d destination) address() url.URL {
	return url.URL{Scheme: "https", Host: d.host, Path: d.repository}
}

func (p Provider) normalize() (Provider, error) {
	host, err := gateway.NormalizeGitHost(p.Host)
	if err != nil || !identifier(p.ID) {
		return Provider{}, fmt.Errorf("a Git provider needs an ID and a host name")
	}
	p.Host = host
	if p.Organisation != "" && !organisation(p.Organisation) {
		return Provider{}, fmt.Errorf("a Git provider has an invalid organisation")
	}
	p.Organisation = strings.ToLower(p.Organisation)
	switch p.Kind {
	case github:
		if host == "github.com" && p.Organisation != "" {
			return p, nil
		}
	case githubEnterprise:
		if host != "github.com" && host != azureHost && !strings.HasSuffix(host, legacyAzureHost) {
			return p, nil
		}
	case azureDevOps:
		if p.Organisation != "" && (host == azureHost || host == p.Organisation+legacyAzureHost) {
			return p, nil
		}
	}
	return Provider{}, fmt.Errorf("the Git provider kind, host and organisation do not match")
}

func identifier(value string) bool {
	return organisation(value) && value == strings.ToLower(value)
}

func organisation(value string) bool {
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

func repositorySegment(value string, azure bool) bool {
	if value == "" || value == "." || value == ".." || strings.TrimSpace(value) != value ||
		(azure && strings.HasSuffix(value, ".")) {
		return false
	}
	for _, c := range value {
		if asciiLetterOrDigit(c) || strings.ContainsRune("._-", c) {
			continue
		}
		if azure && (c == ' ' || unicode.IsLetter(c) || unicode.IsNumber(c) || unicode.IsMark(c)) {
			continue
		}
		return false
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
	if len(parts) < 4 || len(parts) > 7 || strings.Contains(parts[0], "%") {
		return d, false
	}
	host, err := gateway.NormalizeGitHost(parts[0])
	if err != nil {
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
	var mediaType, query string
	switch {
	case r.Method == http.MethodGet && operation == "refs" && parts[repoEnd-1] == "info" &&
		(r.URL.RawQuery == "service=git-upload-pack" || r.URL.RawQuery == "service=git-receive-pack") && r.ContentLength == 0:
		operation = "info/refs"
		query = r.URL.RawQuery
		mediaType = "application/x-" + strings.TrimPrefix(query, "service=") + "-advertisement"
		repoEnd--
	case r.Method == http.MethodPost && (operation == "git-upload-pack" || operation == "git-receive-pack") &&
		r.URL.RawQuery == "" && r.Header.Get("Content-Type") == "application/x-"+operation+"-request":
		mediaType = "application/x-" + operation + "-result"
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
		operation: operation, query: query, mediaType: mediaType,
	}, true
}

func repositoryOrganisation(host string, repository []string) (string, bool) {
	if host == azureHost || strings.HasSuffix(host, legacyAzureHost) {
		return azureOrganisation(host, repository)
	}
	if len(repository) != 2 || !organisation(repository[0]) || !repositorySegment(repository[1], false) {
		return "", false
	}
	return strings.ToLower(repository[0]), true
}

func azureOrganisation(host string, repository []string) (string, bool) {
	var org string
	if host == azureHost {
		if len(repository) < 3 || !organisation(repository[0]) {
			return "", false
		}
		org = strings.ToLower(repository[0])
		repository = repository[1:]
	} else {
		org = strings.TrimSuffix(host, legacyAzureHost)
		if !organisation(org) {
			return "", false
		}
	}
	// The project segment is optional. The organisation is the first
	// segment on dev.azure.com and is in the host on visualstudio.com.
	if len(repository) == 3 && repositorySegment(repository[0], true) {
		repository = repository[1:]
	}
	if len(repository) != 2 || repository[0] != "_git" || !repositorySegment(repository[1], true) {
		return "", false
	}
	return org, true
}
