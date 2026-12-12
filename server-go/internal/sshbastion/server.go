package sshbastion

import (
	"context"
	"errors"
	"log/slog"
	"net"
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
	HandshakeTimeout time.Duration
	AuthorizeTimeout time.Duration
	DialTimeout      time.Duration
	Logger           *slog.Logger
	// MaxPendingHandshakes caps connections that have not finished logging in.
	MaxPendingHandshakes int
	// MaxPendingHandshakesPerSource caps them per client address (per /64
	// for IPv6), so one source cannot take every slot.
	MaxPendingHandshakesPerSource int
}

// Server is the bastion: public-key login, direct-tcpip forwards, nothing else.
type Server struct {
	config           *ssh.ServerConfig
	keys             KeyDirectory
	auth             Authorizer
	dialer           Dialer
	logger           *slog.Logger
	handshakeTimeout time.Duration
	authorizeTimeout time.Duration
	dialTimeout      time.Duration
	pending          *pendingLimiter
	drops            *dropReporter

	refusedChannels    atomic.Int64
	refusedRequests    atomic.Int64
	droppedConnections atomic.Int64
}

// Stats are the server's refusal counts since start.
type Stats struct {
	RefusedChannels int64
	RefusedRequests int64
	// DroppedConnections were closed unserved because a pending-handshake
	// cap was full.
	DroppedConnections int64
}

type identity struct {
	keyID       string
	fingerprint string
}

// New builds a server, refusing an incomplete config.
func New(cfg Config) (*Server, error) {
	if cfg.HostKey == nil || cfg.Keys == nil || cfg.Authorizer == nil || cfg.Dialer == nil {
		return nil, errors.New("sshbastion: host key, key directory, authorizer and dialer are required")
	}
	s := &Server{
		keys:             cfg.Keys,
		auth:             cfg.Authorizer,
		dialer:           cfg.Dialer,
		logger:           cfg.Logger,
		handshakeTimeout: orDefault(cfg.HandshakeTimeout, defaultHandshakeTimeout),
		authorizeTimeout: orDefault(cfg.AuthorizeTimeout, defaultAuthorizeTimeout),
		dialTimeout:      orDefault(cfg.DialTimeout, defaultDialTimeout),
		pending: newPendingLimiter(orDefault(cfg.MaxPendingHandshakes, defaultMaxPendingHandshakes),
			orDefault(cfg.MaxPendingHandshakesPerSource, defaultMaxPendingHandshakesPerSource)),
	}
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
		DroppedConnections: s.droppedConnections.Load()}
}

// Serve accepts on ln until ctx ends (then it returns nil after every
// connection has closed) or ln is closed. Any other accept error, such as
// running out of file descriptors, is retried after a growing pause.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	defer stop()
	var conns sync.WaitGroup
	defer conns.Wait()
	flushCtx, endFlush := context.WithCancel(ctx)
	defer endFlush()
	conns.Go(func() { s.flushDrops(flushCtx) })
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
		s.logger.Warn("accept failed, retrying", "error", err.Error(), "backoff", backoff.String())
		if !sleepCtx(ctx, backoff) {
			return nil
		}
	}
}

// admit serves conn when a pending-handshake slot is free, both in total and
// for its source, and drops it otherwise.
func (s *Server) admit(ctx context.Context, conns *sync.WaitGroup, conn net.Conn) {
	from := sourceOf(conn.RemoteAddr())
	if !s.pending.acquire(from) {
		s.droppedConnections.Add(1)
		s.drops.record(time.Now())
		_ = conn.Close()
		return
	}
	conns.Go(func() { s.serveConn(ctx, conn, from) })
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
		s.logger.Debug("handshake failed", "client_ip", clientIP(conn.RemoteAddr()))
		return
	}
	defer sconn.Close()
	_ = conn.SetDeadline(time.Time{})

	id, ok := identityFrom(sconn.Permissions)
	if !ok {
		return
	}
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
	return identity{keyID: perms.Extensions[extKeyID], fingerprint: perms.Extensions[extFingerprint]}, true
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
