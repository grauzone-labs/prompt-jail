package access

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"testing"
	"time"
)

func TestAccessUserFacingSSHHalfCloseLeavesOtherDirectionOpen(t *testing.T) {
	upstream, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 3)})
	if err != nil {
		t.Fatal(err)
	}
	defer upstream.Close()
	config := testConfig()
	config.UserFacingSSH = true
	config.UserFacingSSHPort = upstream.Addr().(*net.TCPAddr).AddrPort().Port()
	if err := upstream.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	server := listenAccess(t, config)
	client := accessConn(t, server, 5*time.Second)
	credential := base64.StdEncoding.EncodeToString([]byte("prompt-jail:" + testToken))
	if _, err := fmt.Fprintf(client, "CONNECT prompt-jail-ssh:22 HTTP/1.1\r\nHost: prompt-jail-ssh:22\r\nProxy-Authorization: Basic %s\r\n\r\n", credential); err != nil {
		t.Fatal(err)
	}
	upstreamConn, err := upstream.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	defer upstreamConn.Close()
	if err := upstreamConn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	input := bufio.NewReader(client)
	response, err := http.ReadResponse(input, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT status = %d, want 200", response.StatusCode)
	}
	if err := upstreamConn.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if _, err := input.ReadByte(); err != io.EOF {
		t.Fatalf("client read = %v, want EOF from the agent container", err)
	}
	const request = "bytes still travel to the agent container"
	if _, err := io.WriteString(client, request); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(request))
	if _, err := io.ReadFull(upstreamConn, got); err != nil || string(got) != request {
		t.Fatalf("upstream read = %q, %v, want %q", got, err, request)
	}
}

func TestAccessAcceptsStandardHTTPProxyCredentials(t *testing.T) {
	upstream, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 3)})
	if err != nil {
		t.Fatal(err)
	}
	defer upstream.Close()
	config := testConfig()
	config.UserFacingSSH = true
	config.UserFacingSSHPort = upstream.Addr().(*net.TCPAddr).AddrPort().Port()
	server := listenAccess(t, config)
	stopAfterConnect := errors.New("stop after receiving a CONNECT response")
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		Proxy: http.ProxyURL(&url.URL{
			Scheme: "http", Host: server.Address().String(), User: url.UserPassword("prompt-jail", testToken),
		}),
		OnProxyConnectResponse: func(_ context.Context, _ *url.URL, _ *http.Request, response *http.Response) error {
			if response.StatusCode != http.StatusOK {
				t.Errorf("standard proxy client CONNECT status = %d, want 200", response.StatusCode)
			}
			return stopAfterConnect
		},
	}}
	defer client.CloseIdleConnections()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://prompt-jail-ssh:22", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Do(request)
	if !errors.Is(err, stopAfterConnect) {
		t.Fatalf("client.Do = %v, want the CONNECT response hook to stop it", err)
	}
}
