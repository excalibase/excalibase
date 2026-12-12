package sshbastion

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"time"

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
	// The connection and global caps are checked before the control plane
	// is asked, so a flood of opens costs it nothing.
	releaseChannel, ok := s.holdChannel(id)
	if !ok {
		s.refuseChannelCap(nc, id)
		return
	}
	defer releaseChannel()
	grant, ok := s.authorize(ctx, AuthorizeRequest{KeyID: id.keyID, Host: target.host, Port: target.port, ClientIP: clientIP})
	if !ok {
		s.refuseForward(nc, id, grant.Reason)
		return
	}
	owners := []slotLimit{{key: slotUserPrefix + grant.UserID, max: s.limits.channelsPerUser},
		{key: slotProjectPrefix + grant.ProjectID, max: s.limits.channelsPerProject}}
	if !s.slots.acquire(owners...) {
		s.refuseChannelCap(nc, id)
		return
	}
	defer s.slots.release(owners...)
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
	if pipe(ch, reqs, backend, s.serveChannelRequests, s.limits.forwardIdle) {
		s.idleClosed.Add(1)
	}
	s.logger.Info("forward closed", logKeyID, id.keyID, logSessionID, grant.SessionID)
}

// holdChannel takes a slot of this connection's channel cap and of the global
// one, or neither; the returned func gives both back.
func (s *Server) holdChannel(id identity) (func(), bool) {
	local := slotLimit{key: slotAllChannels, max: s.limits.channelsPerConnection}
	global := slotLimit{key: slotAllChannels, max: s.limits.channels}
	if !id.channels.acquire(local) {
		return nil, false
	}
	if !s.slots.acquire(global) {
		id.channels.release(local)
		return nil, false
	}
	return func() {
		s.slots.release(global)
		id.channels.release(local)
	}, true
}

// refuseChannelCap refuses an open over a channel cap with ResourceShortage,
// which clients report as a temporary failure.
func (s *Server) refuseChannelCap(nc ssh.NewChannel, id identity) {
	s.refusedChannels.Add(1)
	s.logger.Info("forward refused", logKeyID, id.keyID, logReason, "channel_cap")
	_ = nc.Reject(ssh.ResourceShortage, msgChannelCap)
}

// authorize asks the control plane; an error or an allow without an address
// or an owner is a refusal (fail closed). Nothing is cached or shared between opens.
func (s *Server) authorize(ctx context.Context, req AuthorizeRequest) (Grant, bool) {
	authCtx, cancel := context.WithTimeout(ctx, s.authorizeTimeout)
	defer cancel()
	grant, err := s.auth.Authorize(authCtx, req)
	if err != nil {
		return Grant{Reason: "unavailable"}, false
	}
	if !usableGrant(grant) {
		return Grant{Reason: grant.Reason}, false
	}
	return grant, true
}

// usableGrant reports an allow that names its address and its owners: the
// per-user and per-project caps key on the owners, so an allow without them
// would share one cap with every other such allow.
func usableGrant(grant Grant) bool {
	return grant.Allow && grant.UserID != "" && grant.ProjectID != "" &&
		grant.InternalHost != "" && grant.InternalPort >= 1 && grant.InternalPort <= maxPort
}

func (s *Server) refuseForward(nc ssh.NewChannel, id identity, reason string) {
	s.refusedChannels.Add(1)
	s.logger.Info("forward refused", logKeyID, id.keyID, logReason, logField(reason))
	_ = nc.Reject(ssh.Prohibited, msgProhibited)
}

// pipe copies both ways with bounded buffers. A clean EOF on one side is
// passed on as a half-close, so a reply sent after the client's EOF still
// arrives; an error on either side closes both. Both close once both
// directions are done, when the client closes the channel (reqs ends), or
// when no byte moved either way for idle; it reports that last case.
func pipe(ch ssh.Channel, reqs <-chan *ssh.Request, backend net.Conn, serveRequests func(<-chan *ssh.Request), idle time.Duration) bool {
	var once sync.Once
	closeBoth := func() {
		_ = ch.Close()
		_ = backend.Close()
	}
	go func() {
		serveRequests(reqs)
		// The channel is gone: the client closed it or the connection died.
		_ = backend.Close()
	}()
	activity := newActivity()
	idleDone := make(chan struct{})
	idled := make(chan bool, 1)
	go func() { idled <- activity.closeWhenIdle(idle, idleDone, func() { once.Do(closeBoth) }) }()
	var wg sync.WaitGroup
	copyHalf := func(dst io.Writer, src io.Reader, closeWrite func()) {
		_, err := io.CopyBuffer(dst, src, make([]byte, copyBufferBytes))
		if err != nil {
			once.Do(closeBoth)
			return
		}
		closeWrite()
	}
	wg.Go(func() { copyHalf(backend, activity.reader(ch), func() { closeWriteOrClose(backend) }) })
	wg.Go(func() { copyHalf(ch, activity.reader(backend), func() { _ = ch.CloseWrite() }) })
	wg.Wait()
	once.Do(closeBoth)
	close(idleDone)
	return <-idled
}

// closeWriteOrClose half-closes conn when it can, and closes it otherwise.
func closeWriteOrClose(conn net.Conn) {
	if half, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = half.CloseWrite()
		return
	}
	_ = conn.Close()
}
