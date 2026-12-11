package credentialbroker

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func FuzzGitDestination(f *testing.F) {
	f.Add("/git/github.com/team/project.git/info/refs?service=git-upload-pack")
	f.Add("/git/dev.azure.com/team/Project%20Name/_git/Repo/info/refs?service=git-receive-pack")
	f.Add("/git/extra.example/group/team/project.git/info/refs?service=git-upload-pack")
	f.Add("/git/github.com/team/invalid%2Fname/info/refs?service=git-upload-pack")
	f.Fuzz(func(t *testing.T, target string) {
		request, err := http.NewRequest(http.MethodGet, target, nil)
		if err != nil {
			return
		}
		dest, valid := parseDestination(request)
		if !valid {
			return
		}
		address := dest.address()
		rebuilt, err := url.Parse(address.String())
		if err != nil || rebuilt.Scheme != "https" || rebuilt.Hostname() != dest.host ||
			rebuilt.User != nil || rebuilt.RawQuery != "" || rebuilt.Fragment != "" ||
			rebuilt.Port() != "" || strings.ContainsAny(rebuilt.Path, "\\%") {
			t.Fatal("accepted destination did not rebuild as a plain HTTPS repository address")
		}
		for _, segment := range strings.Split(strings.TrimPrefix(rebuilt.Path, "/"), "/") {
			if segment == "" || segment == "." || segment == ".." {
				t.Fatal("accepted destination contained an ambiguous path segment")
			}
		}
	})
}
