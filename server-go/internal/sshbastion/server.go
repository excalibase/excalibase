package sshbastion

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	defaultHandshakeTimeout = 10 * time.Second
	defaultAuthorizeTimeout = 5 * time.Second
	defaultDialTimeout      = 10 * time.Second
	minAcceptBackoff        = 5 * time.Millisecond
	maxAcceptBackoff        = time.Second
	maxLogFieldRunes        = 64

	logKeyID     = "key_id"
	logSessionID = "session_id"
	logProjectID = "project_id"
	logReason    = "reason"

	// The authenticated key travels only in ssh.Permissions, which x/crypto
	// fills from the key that actually signed (never a key merely offered).
	extKeyID       = "excalibase-key-id"
	extFingerprint = "excalibase-key-fingerprint"
)

var errKeyRefused = errors.New("key refused")

// Config is everything one server needs. HostKey, Keys, Authorizer and Dialer
// are required; zero timeouts and caps take the defaults.
type Config struct {
	HostKey          ssh.Signer
	Keys             KeyDirectory
	Authorizer       Authorizer
	Dialer           Dialer
	Reports          ReportSink
	HandshakeTimeout time.Duration
	AuthorizeTimeout time.Duration
	DialTimeout      time.Duration
	Logger           *slog.Logger
	// MaxPendingHandshakes caps connections that have not finished logging in.
	MaxPendingHandshakes int
	// MaxPendingHandshakesPerSource caps them per client address (per /64
	// for IPv6), so one source cannot take every slot.
	MaxPendingHandshakesPerSource int
	// PendingDropStart is where pending handshakes start being dropped at
	// random, with a chance that grows to one at MaxPendingHandshakes.
	PendingDropStart int
	// AcceptPerSecond and AcceptBurst bound new connections per source.
	AcceptPerSecond float64
	AcceptBurst     int
	// MaxConnections caps open connections, logged in or not.
	MaxConnections int
	// MaxConnectionsPerSource and MaxConnectionsPerKey cap logged-in
	// connections per client address and per key.
	MaxConnectionsPerSource int
	MaxConnectionsPerKey    int
	// The channel caps: per connection, in total, per user and per project.
	MaxChannelsPerConnection int
	MaxChannels              int
	MaxChannelsPerUser       int
	MaxChannelsPerProject    int
	// A connection that misses KeepaliveMaxMissed keepalives in a row, sent
	// every KeepaliveInterval, is closed.
	KeepaliveInterval  time.Duration
	KeepaliveMaxMissed int
	// ForwardIdleTimeout closes a forward with no bytes either way for that long.
	ForwardIdleTimeout time.Duration
	// ReportQueueSize bounds the closes waiting to be sent; ReportInterval
	// is how often they are sent.
	ReportQueueSize int
	ReportInterval  time.Duration
	// DenyList, Events and Rechecker are the control plane's deny-list, its
	// report of failed logins and churn suspensions, and its recheck of live
	// tunnels. All three are required.
	DenyList  DenySource
	Events    EventSink
	Rechecker Rechecker
	// The deny-list is pulled every DenyPullInterval, as a full snapshot every
	// DenySnapshotInterval, so a missed entry is bounded.
	DenyPullInterval     time.Duration
	DenySnapshotInterval time.Duration
	// Live tunnels are rechecked every RecheckInterval; RecheckMaxMissed
	// missed in a row close them all. No tunnel outlives MaxTunnelLifetime.
	RecheckInterval   time.Duration
	RecheckMaxMissed  int
	MaxTunnelLifetime time.Duration
	// A key with more than ChurnLimit forwards shorter than ChurnShortOpen
	// within ChurnWindow is suspended for ChurnSuspension: that key only.
	ChurnShortOpen  time.Duration
	ChurnLimit      int
	ChurnWindow     time.Duration
	ChurnSuspension time.Duration
	// MaxPendingEvents bounds the events waiting to be sent.
	MaxPendingEvents int
	// NodeCIDRs are our nodes' addresses. When SourceWatchMinimum or more
	// connections within SourceWatchWindow all come from them or from
	// internal ranges, the client address is being lost and Ready fails.
	NodeCIDRs          []netip.Prefix
	SourceWatchWindow  time.Duration
	SourceWatchMinimum int
	// draw replaces the early drop's random draw in tests.
	draw func() float64
	// now replaces the clock of the bans, the recheck, the churn count and the
	// readiness watch in tests.
	now func() time.Time
}

// Server is the bastion: public-key login, direct-tcpip forwards, nothing else.
type Server struct {
	config           *ssh.ServerConfig
	keys             KeyDirectory
	auth             Authorizer
	dialer           Dialer
	reports          *reportQueue
	logger           *slog.Logger
	handshakeTimeout time.Duration
	authorizeTimeout time.Duration
	dialTimeout      time.Duration
	pending          *pendingLimiter
	drops            *dropReporter
	limits           limits
	rate             *acceptRate
	networkRate      *acceptRate
	slots            *slots
	draw             func() float64
	now              func() time.Time
	bans             banSettings
	deny             *denyCopy
	denySource       DenySource
	events           *eventTally
	eventSink        EventSink
	rechecker        Rechecker
	live             *liveSet
	recheckBatch     int
	churn            *churnTracker
	watch            *sourceWatch

	refusedChannels    atomic.Int64
	refusedRequests    atomic.Int64
	droppedConnections atomic.Int64
	refusedConnections atomic.Int64
	keepaliveClosed    atomic.Int64
	idleClosed         atomic.Int64
	bannedConnections  atomic.Int64
	failedDenyPulls    atomic.Int64
	malformedDeny      atomic.Int64
	failedEvents       atomic.Int64
	missedRechecks     atomic.Int64
	churnSuspensions   atomic.Int64
}

// Stats are the server's refusal counts since start.
type Stats struct {
	RefusedChannels int64
	RefusedRequests int64
	// DroppedConnections were closed unserved, before the handshake, by the
	// accept rate, the connection cap or a pending-handshake cap.
	DroppedConnections int64
	// RefusedConnections logged in but were closed by a per-source or
	// per-key cap.
	RefusedConnections int64
	// KeepaliveClosed stopped answering keepalives; IdleClosed are forwards
	// closed for carrying no bytes.
	KeepaliveClosed int64
	IdleClosed      int64
	// DroppedReports are closes never queued for the control plane (the
	// queue was full or the close malformed); FailedReports were queued but
	// their send failed. The recheck closes the rows either leaves open.
	DroppedReports int64
	FailedReports  int64
	// BannedConnections were closed at accept for a banned address.
	BannedConnections int64
	// FailedDenyPulls kept the last copy; MalformedDenyEntries were skipped.
	FailedDenyPulls      int64
	MalformedDenyEntries int64
	// DroppedEvents found the tally full; FailedEvents were sent and failed.
	DroppedEvents int64
	FailedEvents  int64
	// MissedRechecks failed; ChurnSuspensions suspended a key.
	MissedRechecks   int64
	ChurnSuspensions int64
}

type identity struct {
	keyID       string
	fingerprint string
	// channels counts this connection's open channels.
	channels *slots
}

// New builds a server, refusing an incomplete config.
func New(cfg Config) (*Server, error) {
	if cfg.HostKey == nil || cfg.Keys == nil || cfg.Authorizer == nil || cfg.Dialer == nil || cfg.Reports == nil ||
		cfg.DenyList == nil || cfg.Events == nil || cfg.Rechecker == nil {
		return nil, errors.New("sshbastion: host key, key directory, authorizer, dialer, report sink, deny-list, event sink and rechecker are required")
	}
	s := &Server{
		keys:             cfg.Keys,
		auth:             cfg.Authorizer,
		dialer:           cfg.Dialer,
		reports:          newReportQueue(cfg.Reports, orDefault(cfg.ReportQueueSize, defaultReportQueueSize), orDefault(cfg.ReportInterval, defaultReportInterval)),
		logger:           cfg.Logger,
		handshakeTimeout: orDefault(cfg.HandshakeTimeout, defaultHandshakeTimeout),
		authorizeTimeout: orDefault(cfg.AuthorizeTimeout, defaultAuthorizeTimeout),
		dialTimeout:      orDefault(cfg.DialTimeout, defaultDialTimeout),
		limits:           limitsFrom(cfg),
		slots:            newSlots(),
		draw:             randomFraction,
	}
	if cfg.draw != nil {
		s.draw = cfg.draw
	}
	s.setUpBans(cfg)
	s.pending = newPendingLimiter(s.limits.pendingTotal, s.limits.pendingPerSource)
	s.rate = newAcceptRate(s.limits.acceptPerSecond, s.limits.acceptBurst, time.Now)
	s.networkRate = newAcceptRate(s.limits.acceptPerSecond*networkAcceptShare, s.limits.acceptBurst*networkAcceptShare, time.Now)
	if s.logger == nil {
		s.logger = slog.New(slog.DiscardHandler)
	}
	s.drops = &dropReporter{logger: s.logger, interval: dropLogInterval}
	s.config = newServerConfig(cfg.HostKey, s.publicKey)
	return s, nil
}

func orDefault[T time.Duration | int](value, fallback T) T {
	if value <= 0 {
		return fallback
	}
	return value
}

// Stats reads the refusal counts.
func (s *Server) Stats() Stats {
	return Stats{RefusedChannels: s.refusedChannels.Load(), RefusedRequests: s.refusedRequests.Load(),
		DroppedConnections: s.droppedConnections.Load(), RefusedConnections: s.refusedConnections.Load(),
		KeepaliveClosed: s.keepaliveClosed.Load(), IdleClosed: s.idleClosed.Load(),
		DroppedReports: s.reports.dropped.Load(), FailedReports: s.reports.failed.Load(),
		BannedConnections: s.bannedConnections.Load(), FailedDenyPulls: s.failedDenyPulls.Load(), MalformedDenyEntries: s.malformedDeny.Load(),
		DroppedEvents: s.events.dropped.Load(), FailedEvents: s.failedEvents.Load(),
		MissedRechecks: s.missedRechecks.Load(), ChurnSuspensions: s.churnSuspensions.Load()}
}

// setUpBans builds the deny-list copy, the event tally, the live set, the
// churn count and the readiness watch.
func (s *Server) setUpBans(cfg Config) {
	s.now = time.Now
	if cfg.now != nil {
		s.now = cfg.now
	}
	s.bans = banSettingsFrom(cfg)
	s.deny, s.denySource = newDenyCopy(), cfg.DenyList
	s.events, s.eventSink = newEventTally(s.bans.maxPendingEvents), cfg.Events
	s.rechecker, s.live, s.recheckBatch = cfg.Rechecker, newLiveSet(), maxRecheckBatch
	s.churn = newChurnTracker(s.bans.churn, s.now)
	s.watch = newSourceWatch(cfg.NodeCIDRs, s.bans.watchWindow, s.bans.watchMinimum, s.now)
}

// Serve accepts on ln until ctx ends (then it returns nil after every
// connection has closed) or ln is closed. Any other accept error, such as
// running out of file descriptors, is retried after a growing pause.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	defer stop()
	// Reports outlive the connections: the last closes are sent after every
	// connection has ended.
	reportCtx, endReports := context.WithCancel(context.WithoutCancel(ctx))
	var reporting sync.WaitGroup
	reporting.Go(func() { s.reports.run(reportCtx) })
	reporting.Go(func() { s.runEvents(reportCtx) })
	defer reporting.Wait()
	defer endReports()
	var conns sync.WaitGroup
	defer conns.Wait()
	flushCtx, endFlush := context.WithCancel(ctx)
	defer endFlush()
	conns.Go(func() { s.flushDrops(flushCtx) })
	conns.Go(func() { s.runDenyPull(flushCtx) })
	conns.Go(func() { s.runRecheck(flushCtx) })
	backoff := time.Duration(0)
	for {
		conn, err := ln.Accept()
		if err == nil {
			backoff = 0
			s.admit(ctx, &conns, conn)
			continue
		}
		if ctx.Err() != nil {
			return nil
		}
		if errors.Is(err, net.ErrClosed) {
			return err
		}
		backoff = nextBackoff(backoff)
		s.logger.Warn("accept failed, retrying", "error", logField(err.Error()), "backoff", backoff.String())
		if !sleepCtx(ctx, backoff) {
			return nil
		}
	}
}

// admit serves conn when its host and its network are within the accept rate, the
// connection cap has room, the early drop spares it and a pending-handshake
// slot is free, both in total and for its source; it drops it otherwise.
func (s *Server) admit(ctx context.Context, conns *sync.WaitGroup, conn net.Conn) {
	conn = s.watchSource(conn)
	if ip, ok := addrOf(conn.RemoteAddr()); ok && s.denied(ip) {
		s.bannedConnections.Add(1)
		s.countRefused(ip)
		_ = conn.Close()
		return
	}
	from := sourceOf(conn.RemoteAddr())
	all := slotLimit{key: slotAllConnections, max: s.limits.connections}
	if !s.rate.allow(from.host) || !s.networkRate.allow(from.network) || !s.slots.acquire(all) {
		s.drop(conn)
		return
	}
	if earlyDrop(s.pending.size(), s.limits.pendingDropStart, s.limits.pendingTotal, s.draw()) || !s.pending.acquire(from) {
		s.slots.release(all)
		s.drop(conn)
		return
	}
	conns.Go(func() {
		defer s.slots.release(all)
		s.serveConn(ctx, conn, from)
	})
}

func (s *Server) drop(conn net.Conn) {
	s.droppedConnections.Add(1)
	s.drops.record(time.Now())
	_ = conn.Close()
}

// flushDrops reports the tail of a drop burst until ctx ends.
func (s *Server) flushDrops(ctx context.Context) {
	ticker := time.NewTicker(dropLogInterval)
	defer ticker.Stop()
	for {
		select {
		case now := <-ticker.C:
			s.drops.flush(now)
		case <-ctx.Done():
			return
		}
	}
}

func nextBackoff(previous time.Duration) time.Duration {
	if previous == 0 {
		return minAcceptBackoff
	}
	return min(previous*2, maxAcceptBackoff)
}

// sleepCtx waits d and reports false when ctx ended first.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func (s *Server) serveConn(ctx context.Context, conn net.Conn, from source) {
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	_ = conn.SetDeadline(time.Now().Add(s.handshakeTimeout))
	sconn, chans, reqs, err := ssh.NewServerConn(conn, s.config)
	s.pending.release(from)
	if err != nil {
		client := clientIP(conn.RemoteAddr())
		s.logger.Debug("handshake failed", "client_ip", logField(client))
		if probe, ok := conn.(*firstByteConn); ok && probe.silent() {
			// A node or internal address that sent nothing is a kubelet probe,
			// not a login attempt: no event, so no failed login under a router address.
			return
		}
		s.events.add(eventKey{outcome: outcomeAuthFailed, reason: reasonNoLogin, clientIP: client}, s.now())
		return
	}
	defer sconn.Close()
	_ = conn.SetDeadline(time.Time{})

	id, ok := identityFrom(sconn.Permissions)
	if !ok {
		return
	}
	held := []slotLimit{{key: slotSourcePrefix + from.host, max: s.limits.connectionsPerSource},
		{key: slotKeyPrefix + id.keyID, max: s.limits.connectionsPerKey}}
	if !s.slots.acquire(held...) {
		s.refusedConnections.Add(1)
		s.logger.Info("connection refused", logKeyID, logField(id.keyID), logReason, "connection_cap")
		return
	}
	defer s.slots.release(held...)
	done := make(chan struct{})
	defer close(done)
	go s.keepalive(sconn, done)
	go s.serveGlobalRequests(reqs)
	client := clientIP(conn.RemoteAddr())
	var channels sync.WaitGroup
	for nc := range chans {
		channels.Go(func() { s.handleChannel(ctx, id, client, nc) })
	}
	channels.Wait()
}

// publicKey answers from the local key copy. Its result is bound by x/crypto
// to this exact key; nothing is remembered here between calls.
func (s *Server) publicKey(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
	if !isAcceptedKeyType(key.Type()) {
		return nil, errKeyRefused
	}
	fingerprint := ssh.FingerprintSHA256(key)
	keyID, ok := s.keys.KeyIDFor(fingerprint)
	if !ok || keyID == "" {
		return nil, errKeyRefused
	}
	return &ssh.Permissions{Extensions: map[string]string{extKeyID: keyID, extFingerprint: fingerprint}}, nil
}

// identityFrom reads the authenticated key back from the connection.
func identityFrom(perms *ssh.Permissions) (identity, bool) {
	if perms == nil || perms.Extensions[extKeyID] == "" {
		return identity{}, false
	}
	return identity{keyID: perms.Extensions[extKeyID], fingerprint: perms.Extensions[extFingerprint], channels: newSlots()}, true
}

func clientIP(addr net.Addr) string {
	if tcp, ok := addr.(*net.TCPAddr); ok {
		return tcp.AddrPort().Addr().Unmap().String()
	}
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		return ""
	}
	return host
}

// logField makes a value safe for one log field: at most 64 runes, anything
// non-printable escaped.
func logField(value string) string {
	runes := []rune(value)
	if len(runes) > maxLogFieldRunes {
		value = string(runes[:maxLogFieldRunes])
	}
	quoted := strconv.QuoteToASCII(value)
	return quoted[1 : len(quoted)-1]
}
