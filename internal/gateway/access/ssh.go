package access

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"sync"
	"time"
)

const maxSSHSessions = 128

// setSSH runs with the policy lock held. The backend sets both endpoints;
// a client on the relay can only connect to that user-facing SSH service.
func (s *Server) setSSH(enabled bool) error {
	if enabled == (s.ssh != nil) {
		return nil
	}
	if !enabled {
		s.ssh.close()
		s.ssh = nil
		return nil
	}
	if s.sshListen.Port() == 0 {
		return errors.New("configure the listener and agent container ports before enabling the SSH relay")
	}
	listener, err := net.ListenTCP("tcp", net.TCPAddrFromAddrPort(s.sshListen))
	if err != nil {
		return fmt.Errorf("cannot listen for user-facing SSH: %w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	relay := &sshRelay{listener: listener, target: s.sshTarget, ctx: ctx, cancel: cancel}
	relay.running.Go(relay.serve)
	s.ssh = relay
	return nil
}

type sshRelay struct {
	listener *net.TCPListener
	target   netip.AddrPort
	ctx      context.Context
	cancel   context.CancelFunc
	running  sync.WaitGroup
}

func (r *sshRelay) close() {
	r.listener.Close()
	r.cancel()
	r.running.Wait()
}

func (r *sshRelay) serve() {
	slots := make(chan struct{}, maxSSHSessions)
	for {
		select {
		case slots <- struct{}{}:
		case <-r.ctx.Done():
			return
		}
		client, err := r.listener.AcceptTCP()
		if err != nil {
			<-slots
			select {
			case <-r.ctx.Done():
				return
			case <-time.After(50 * time.Millisecond):
				continue
			}
		}
		r.running.Go(func() {
			defer func() { <-slots }()
			r.forward(client)
		})
	}
}

func (r *sshRelay) forward(client *net.TCPConn) {
	defer client.Close()
	dialer := net.Dialer{Timeout: dialTimeout}
	conn, err := dialer.DialContext(r.ctx, "tcp", r.target.String())
	if err != nil {
		return
	}
	upstream := conn.(*net.TCPConn)
	defer upstream.Close()
	stop := context.AfterFunc(r.ctx, func() {
		client.Close()
		upstream.Close()
	})
	defer stop()

	done := make(chan struct{})
	go func() {
		defer close(done)
		copySSH(upstream, client)
	}()
	copySSH(client, upstream)
	<-done
}

func copySSH(to, from *net.TCPConn) {
	if _, err := io.Copy(to, from); err == nil && to.CloseWrite() == nil {
		return
	}
	to.Close()
	from.Close()
}
