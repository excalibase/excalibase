package sshbastion

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"

	"golang.org/x/crypto/ssh"
)

const (
	// maxForwardHostBytes is the longest selector host (a DNS name).
	maxForwardHostBytes = 255
	maxPort             = 65535
	copyBufferBytes     = 32 << 10
)

var errBadForward = errors.New("malformed direct-tcpip payload")

// forwardTarget is the client's selector. The originator address is read for
// validation only and never used.
type forwardTarget struct {
	host string
	port int
}

// parseDirectTCPIP decodes RFC 4254 7.2 strictly: no trailing bytes, both
// addresses of at most 255 bytes, a host that is not empty and ports in range.
func parseDirectTCPIP(payload []byte) (forwardTarget, error) {
	var msg struct {
		Host     string
		Port     uint32
		OrigAddr string
		OrigPort uint32
	}
	err := ssh.Unmarshal(payload, &msg)
	if err != nil {
		return forwardTarget{}, errBadForward
	}
	if msg.Host == "" || len(msg.Host) > maxForwardHostBytes || len(msg.OrigAddr) > maxForwardHostBytes {
		return forwardTarget{}, errBadForward
	}
	if msg.Port == 0 || msg.Port > maxPort || msg.OrigPort > maxPort {
		return forwardTarget{}, errBadForward
	}
	return forwardTarget{host: msg.Host, port: int(msg.Port)}, nil
}

// openForward authorizes this one open, dials the granted address and copies
// bytes. Any refusal, error or malformed payload refuses the open.
func (s *Server) openForward(ctx context.Context, id identity, clientIP string, nc ssh.NewChannel) {
	target, err := parseDirectTCPIP(nc.ExtraData())
	if err != nil {
		s.refuseForward(nc, id, "malformed")
		return
	}
	grant, ok := s.authorize(ctx, AuthorizeRequest{KeyID: id.keyID, Host: target.host, Port: target.port, ClientIP: clientIP})
	if !ok {
		s.refuseForward(nc, id, grant.Reason)
		return
	}
	dialCtx, cancel := context.WithTimeout(ctx, s.dialTimeout)
	backend, err := s.dialer.Dial(dialCtx, grant)
	cancel()
	if err != nil {
		s.logger.Warn("forward dial failed", logKeyID, id.keyID, logSessionID, grant.SessionID, logProjectID, grant.ProjectID)
		_ = nc.Reject(ssh.ConnectionFailed, msgConnectFailed)
		return
	}
	ch, reqs, err := nc.Accept()
	if err != nil {
		_ = backend.Close()
		return
	}
	s.logger.Info("forward opened", logKeyID, id.keyID, "fingerprint", id.fingerprint, logSessionID, grant.SessionID,
		logProjectID, grant.ProjectID, "engine", logField(grant.Engine))
	go s.serveChannelRequests(reqs)
	pipe(ch, backend)
	s.logger.Info("forward closed", logKeyID, id.keyID, logSessionID, grant.SessionID)
}

// authorize asks the control plane; an error or an allow without an address
// is a refusal (fail closed). Nothing is cached or shared between opens.
func (s *Server) authorize(ctx context.Context, req AuthorizeRequest) (Grant, bool) {
	authCtx, cancel := context.WithTimeout(ctx, s.authorizeTimeout)
	defer cancel()
	grant, err := s.auth.Authorize(authCtx, req)
	if err != nil {
		return Grant{Reason: "unavailable"}, false
	}
	if !grant.Allow || grant.InternalHost == "" || grant.InternalPort < 1 || grant.InternalPort > maxPort {
		return Grant{Reason: grant.Reason}, false
	}
	return grant, true
}

func (s *Server) refuseForward(nc ssh.NewChannel, id identity, reason string) {
	s.refusedChannels.Add(1)
	s.logger.Info("forward refused", logKeyID, id.keyID, logReason, logField(reason))
	_ = nc.Reject(ssh.Prohibited, msgProhibited)
}

// pipe copies both ways with bounded buffers; when either side ends, both
// are closed.
func pipe(ch ssh.Channel, backend net.Conn) {
	var once sync.Once
	closeBoth := func() {
		_ = ch.Close()
		_ = backend.Close()
	}
	var wg sync.WaitGroup
	copyThenClose := func(dst io.Writer, src io.Reader) {
		_, _ = io.CopyBuffer(dst, src, make([]byte, copyBufferBytes))
		once.Do(closeBoth)
	}
	wg.Go(func() { copyThenClose(backend, ch) })
	wg.Go(func() { copyThenClose(ch, backend) })
	wg.Wait()
}
