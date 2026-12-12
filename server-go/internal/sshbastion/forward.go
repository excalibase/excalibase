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
// bytes. Any refusal, error or malformed payload refuses the open; an open
// refused after the control plane allowed it is released at once, so its
// session row does not stay open.
func (s *Server) openForward(ctx context.Context, id identity, clientIP string, nc ssh.NewChannel) {
	target, err := parseDirectTCPIP(nc.ExtraData())
	if err != nil {
		s.refuseForward(nc, id, "malformed")
		return
	}
	// A key suspended for churn is refused here, before any cap or the
	// control plane is spent on it.
	if s.churn.suspended(id.keyID) {
		s.refuseForward(nc, id, reasonChurn)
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
		s.release(grant, reasonChannelCap)
		return
	}
	defer s.slots.release(owners...)
	s.forward(ctx, id, clientIP, grant, nc)
}

// forward dials the grant, accepts the channel and copies until either side
// ends, then reports the close with its byte counts. While it copies it is
// live: a recheck, a run of missed rechecks or the hard lifetime can end it.
func (s *Server) forward(ctx context.Context, id identity, clientIP string, grant Grant, nc ssh.NewChannel) {
	dialCtx, cancel := context.WithTimeout(ctx, s.dialTimeout)
	backend, err := s.dialer.Dial(dialCtx, grant)
	cancel()
	if err != nil {
		s.logger.Warn("forward dial failed", logKeyID, logField(id.keyID), logSessionID, logField(grant.SessionID),
			logProjectID, logField(grant.ProjectID), logReason, reasonDialFailed)
		_ = nc.Reject(ssh.ConnectionFailed, msgConnectFailed)
		s.release(grant, reasonDialFailed)
		return
	}
	ch, reqs, err := nc.Accept()
	if err != nil {
		_ = backend.Close()
		s.release(grant, reasonAcceptError)
		return
	}
	s.logger.Info("forward opened", logKeyID, logField(id.keyID), "fingerprint", logField(id.fingerprint),
		logSessionID, logField(grant.SessionID), logProjectID, logField(grant.ProjectID), "engine", logField(grant.Engine))
	tunnel, untrack := s.track(grant.SessionID, func() {
		_ = ch.Close()
		_ = backend.Close()
	})
	result := pipe(ch, reqs, backend, s.serveChannelRequests, s.limits.forwardIdle)
	untrack()
	reason := reasonClosed
	switch {
	case tunnel.closedFor() != "":
		reason = tunnel.closedFor()
	case result.idled:
		s.idleClosed.Add(1)
		reason = reasonIdle
	default:
		s.noteChurn(id, clientIP, tunnel.opened)
	}
	s.reports.enqueue(CloseReport{SessionID: grant.SessionID, BytesIn: result.bytesIn, BytesOut: result.bytesOut, Reason: reason})
	s.logger.Info("forward closed", logKeyID, logField(id.keyID), logSessionID, logField(grant.SessionID), logReason, reason,
		"bytes_in", result.bytesIn, "bytes_out", result.bytesOut)
}

// release reports a granted session closed before it carried a byte.
func (s *Server) release(grant Grant, reason string) {
	s.reports.enqueue(CloseReport{SessionID: grant.SessionID, Reason: reason})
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
	s.logger.Info("forward refused", logKeyID, logField(id.keyID), logReason, reasonChannelCap)
	_ = nc.Reject(ssh.ResourceShortage, msgChannelCap)
}

// authorize asks the control plane; an error or an allow without an address,
// an owner or a well-formed session id is a refusal (fail closed). Nothing is
// cached or shared between opens.
func (s *Server) authorize(ctx context.Context, req AuthorizeRequest) (Grant, bool) {
	authCtx, cancel := context.WithTimeout(ctx, s.authorizeTimeout)
	defer cancel()
	grant, err := s.auth.Authorize(authCtx, req)
	if err != nil {
		return Grant{Reason: "unavailable"}, false
	}
	if !usableGrant(grant) {
		if grant.Allow {
			// The control plane wrote a session row for this allow.
			s.release(grant, reasonBadGrant)
		}
		return Grant{Reason: grant.Reason}, false
	}
	return grant, true
}

// usableGrant reports an allow that names its session, its address and its
// owners: the per-user and per-project caps key on the owners, so an allow
// without them would share one cap with every other such allow, and a forward
// without a session id the control plane made could never be reported.
func usableGrant(grant Grant) bool {
	return grant.Allow && sessionIDShape.MatchString(grant.SessionID) && grant.UserID != "" && grant.ProjectID != "" &&
		grant.InternalHost != "" && grant.InternalPort >= 1 && grant.InternalPort <= maxPort
}

func (s *Server) refuseForward(nc ssh.NewChannel, id identity, reason string) {
	s.refusedChannels.Add(1)
	s.logger.Info("forward refused", logKeyID, logField(id.keyID), logReason, logField(reason))
	_ = nc.Reject(ssh.Prohibited, msgProhibited)
}

// pipeResult is how a forward ended: the bytes from the client to the
// database (in) and back (out), and whether it was closed for idling.
type pipeResult struct {
	bytesIn  int64
	bytesOut int64
	idled    bool
}

// pipe copies both ways with bounded buffers. A clean EOF on one side is
// passed on as a half-close, so a reply sent after the client's EOF still
// arrives; an error on either side closes both. Both close once both
// directions are done, when the client closes the channel (reqs ends), or
// when no byte moved either way for idle.
func pipe(ch ssh.Channel, reqs <-chan *ssh.Request, backend net.Conn, serveRequests func(<-chan *ssh.Request), idle time.Duration) pipeResult {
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
	var result pipeResult
	copyHalf := func(dst io.Writer, src io.Reader, closeWrite func()) int64 {
		n, err := io.CopyBuffer(dst, src, make([]byte, copyBufferBytes))
		if err != nil {
			once.Do(closeBoth)
			return n
		}
		closeWrite()
		return n
	}
	wg.Go(func() { result.bytesIn = copyHalf(backend, activity.reader(ch), func() { closeWriteOrClose(backend) }) })
	wg.Go(func() { result.bytesOut = copyHalf(ch, activity.reader(backend), func() { _ = ch.CloseWrite() }) })
	wg.Wait()
	once.Do(closeBoth)
	close(idleDone)
	result.idled = <-idled
	return result
}

// closeWriteOrClose half-closes conn when it can, and closes it otherwise.
func closeWriteOrClose(conn net.Conn) {
	if half, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = half.CloseWrite()
		return
	}
	_ = conn.Close()
}

// noteChurn counts a forward the client or the database ended; one that ends a
// key's run of short forwards suspends that key and is reported.
func (s *Server) noteChurn(id identity, clientIP string, opened time.Time) {
	now := s.now()
	if !s.churn.record(id.keyID, opened, now) {
		return
	}
	s.churnSuspensions.Add(1)
	s.events.add(eventKey{outcome: outcomeKeyChurn, reason: reasonChurn, keyID: id.keyID, fingerprint: id.fingerprint, clientIP: clientIP}, now)
	s.logger.Warn("key suspended for churn", logKeyID, logField(id.keyID), logReason, reasonChurn,
		"for", s.bans.churn.suspension.String())
}
