package credentialbroker

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func FuzzGitRequestDestination(f *testing.F) {
	f.Add("/git/github.com/team/project.git/info/refs?service=git-upload-pack", false)
	f.Add("/git/dev.azure.com/team/Project%20Name/_git/Repo/info/refs?service=git-receive-pack", false)
	f.Add("/git/extra.example/group/team/project.git/info/refs?service=git-upload-pack", false)
	f.Add("/git/github.com/team/invalid%2Fname/info/refs?service=git-upload-pack", false)
	f.Add("/git/team.visualstudio.com/DefaultCollection/Project/_git/Repo/git-receive-pack", true)
	f.Add("/git/dev.azure.com/team/Project/_git/Repo/git-receive-pack", true)
	f.Fuzz(func(t *testing.T, target string, push bool) {
		method := http.MethodGet
		if push {
			method = http.MethodPost
		}
		request, err := http.NewRequest(method, target, nil)
		if err != nil {
			return
		}
		if push {
			request.Header.Set("Content-Type", "application/x-git-receive-pack-request")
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
		segments := strings.Split(strings.TrimPrefix(rebuilt.Path, "/"), "/")
		for _, segment := range segments {
			if segment == "" || segment == "." || segment == ".." {
				t.Fatal("accepted destination contained an ambiguous path segment")
			}
		}
		organisation := strings.ToLower(segments[0])
		if legacyOrg, ok := strings.CutSuffix(rebuilt.Host, ".visualstudio.com"); ok {
			organisation = legacyOrg
		}
		if dest.organisation != organisation {
			t.Fatal("provider scope does not match the forwarded organisation")
		}
	})
}
