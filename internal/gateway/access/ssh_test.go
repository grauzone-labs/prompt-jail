package access

import (
	"bufio"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

func TestAccessUserFacingSSHHalfCloseLeavesOtherDirectionOpen(t *testing.T) {
	upstream, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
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
	if _, err := fmt.Fprintf(client, "CONNECT prompt-jail-ssh:22 HTTP/1.1\r\nHost: prompt-jail-ssh:22\r\nAuthorization: Basic %s\r\n\r\n", credential); err != nil {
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
