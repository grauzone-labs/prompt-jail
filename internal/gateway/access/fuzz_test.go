package access

import (
	"bufio"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func FuzzAccessRequestTarget(f *testing.F) {
	f.Add("GET / HTTP/1.1\r\nHost: editor.sandbox.localhost:7000\r\n\r\n")
	f.Add("GET http://editor.sandbox.localhost/ HTTP/1.1\r\nHost: editor.sandbox.localhost\r\n\r\n")
	f.Add("CONNECT prompt-jail-ssh:22 HTTP/1.1\r\nHost: prompt-jail-ssh:22\r\n\r\n")
	f.Add("CONNECT prompt-jail-ssh:22 HTTP/1.1\r\nHost: prompt-jail-ssh:22\r\nContent-Length: 1\r\n\r\nx")
	f.Fuzz(func(t *testing.T, wire string) {
		if len(wire) > 4096 {
			return
		}
		r, err := http.ReadRequest(bufio.NewReader(strings.NewReader(wire)))
		if err != nil {
			return
		}
		name, err := routeHost(r)
		if err != nil {
			return
		}
		if r.Method == http.MethodConnect {
			if name != userFacingSSHAuthority || r.RequestURI != userFacingSSHAuthority ||
				r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
				t.Fatal("CONNECT selected a route other than the bodyless user-facing SSH tunnel")
			}
			return
		}
		if r.URL.IsAbs() || name == userFacingSSHAuthority {
			t.Fatal("a tool request escaped origin-form routing")
		}
		if !strings.HasSuffix(name, ".localhost") {
			t.Fatal("a tool request outside .localhost was accepted")
		}
		if strings.ContainsAny(r.Host, "; \t\r\n") {
			t.Fatal("an accepted host can introduce tokens into the browser policy")
		}
	})
}

func FuzzAccessBrowserOrigin(f *testing.F) {
	f.Add("http://editor.sandbox.localhost:7000", "same-origin")
	f.Add("http://editor.sandbox.localhost:7100", "same-site")
	f.Add("null", "")
	f.Add("", "none")
	f.Fuzz(func(t *testing.T, origin, site string) {
		request := &http.Request{Host: "editor.sandbox.localhost:7000", Header: make(http.Header)}
		if origin != "" {
			request.Header.Set("Origin", origin)
		}
		if site != "" {
			request.Header.Set("Sec-Fetch-Site", site)
		}
		if !sameBrowserOrigin(request) {
			return
		}
		if site != "" && site != "none" && site != "same-origin" {
			t.Fatal("a request with foreign browser metadata was accepted")
		}
		if origin != "" {
			parsed, err := url.Parse(origin)
			if err != nil || parsed.Scheme != "http" || !strings.EqualFold(parsed.Host, request.Host) {
				t.Fatal("an origin on another host, scheme or port was accepted")
			}
		}
	})
}
