package sshtunnel

import (
	"context"
	"errors"
	"log"
	"net/netip"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/sshkeys"
)

// Authorizer decides one open from live state.
type Authorizer interface {
	Authorize(ctx context.Context, req service.SSHAuthorizeRequest) domain.SSHDecision
}

// KeyOwners names the user a key belongs to; "" when there is no such key.
type KeyOwners interface {
	KeyOwner(ctx context.Context, keyID string) (string, error)
}

// Limits are the opens allowed per window, per key, per user, per project and
// across the platform. They are counted for allowed opens only and bound how
// fast session rows can grow; each refuses only what it counts.
type Limits struct {
	PerKey     int
	PerUser    int
	PerProject int
	Total      int
	Window     time.Duration
}

// DefaultLimits are the plan's numbers (EXC-966 section 3.7).
func DefaultLimits() Limits {
	return Limits{PerKey: 120, PerUser: 120, PerProject: 300, Total: 20000, Window: time.Minute}
}

// Config is everything the service is tuned by.
type Config struct {
	Limits              Limits
	PerUserInFlight     int
	TotalInFlight       int
	AuthEventsPerMinute int
	MaxRecheck          int
	// EdgeObserveTimeout bounds judging failed logins inside a report.
	EdgeObserveTimeout time.Duration
	// EdgeCountTimeout bounds the whole failed-login observation, count
	// included, so a slow count cannot hold back the churn suspension.
	EdgeCountTimeout time.Duration
	// ChurnSuspension is how long a key a bastion reported for churn is
	// refused, by every replica.
	ChurnSuspension time.Duration
}

// defaultEdgeObserveTimeout leaves the report most of the bastion's 10 s send.
const defaultEdgeObserveTimeout = 3 * time.Second

const defaultEdgeCountTimeout = 3 * time.Second

// defaultChurnSuspension is the plan's (EXC-966 section 3.7).
const defaultChurnSuspension = 15 * time.Minute

// DefaultConfig is the default tuning.
func DefaultConfig() Config {
	return Config{Limits: DefaultLimits(), PerUserInFlight: 8, TotalInFlight: 64, AuthEventsPerMinute: 10000, MaxRecheck: 4096,
		EdgeObserveTimeout: defaultEdgeObserveTimeout, EdgeCountTimeout: defaultEdgeCountTimeout, ChurnSuspension: defaultChurnSuspension}
}

// Service answers the bastion. Nothing it decides is cached or shared between
// calls: every open is decided, counted and written on its own.
type Service struct {
	authorizer Authorizer
	owners     KeyOwners
	counter    ratelimit.Counter
	store      Store
	gate       *FairGate
	refusals   *refusalTally
	guard      FailureGuard
	cfg        Config
	newID      func() (string, error)
	now        func() time.Time
}

var errMissingPart = errors.New("ssh tunnel service: the authorizer, key owners, counter, store and failure guard are all required")

// NewService refuses to be built without any of its parts: a missing check
// must stop the server, not pass silently.
func NewService(authorizer Authorizer, owners KeyOwners, counter ratelimit.Counter, store Store, guard FailureGuard, cfg Config) (*Service, error) {
	if authorizer == nil || owners == nil || counter == nil || store == nil || guard == nil {
		return nil, errMissingPart
	}
	if cfg.EdgeObserveTimeout <= 0 {
		cfg.EdgeObserveTimeout = defaultEdgeObserveTimeout
	}
	if cfg.EdgeCountTimeout <= 0 {
		cfg.EdgeCountTimeout = defaultEdgeCountTimeout
	}
	if cfg.ChurnSuspension <= 0 {
		cfg.ChurnSuspension = defaultChurnSuspension
	}
	return &Service{authorizer: authorizer, owners: owners, counter: counter, store: store, guard: guard,
		gate: NewFairGate(cfg.PerUserInFlight, cfg.TotalInFlight), refusals: newRefusalTally(max(cfg.AuthEventsPerMinute, 1)), cfg: cfg, newID: NewSessionID, now: time.Now}, nil
}

// Opened is the answer to one open: the decision and, when allowed, the id of
// the session row already written.
type Opened struct {
	domain.SSHDecision
	SessionID string
}

// Open answers one channel open. An allow is returned only once its session
// row is committed, so no open goes unrecorded.
func (s *Service) Open(ctx context.Context, req service.SSHAuthorizeRequest) Opened {
	if !sshkeys.ValidID(req.KeyID) || !validAddress(req.ClientIP) {
		return s.refuse(service.SSHAuthorizeRequest{}, "", domain.SSHDenyForbidden)
	}
	// A key one replica suspended for churn is refused by all of them.
	suspended, err := s.store.KeySuspended(ctx, req.KeyID, s.now())
	if err != nil {
		log.Printf("ERROR: ssh open: read the key's suspension: %v", err)
		return s.refuse(req, "", domain.SSHDenyUnavailable)
	}
	if suspended {
		return s.refuse(req, "", domain.SSHDenyKeySuspended)
	}
	owner, err := s.owners.KeyOwner(ctx, req.KeyID)
	if err != nil {
		log.Printf("ERROR: ssh open: read the key's owner: %v", err)
		return s.refuse(req, "", domain.SSHDenyUnavailable)
	}
	if owner == "" {
		return s.refuse(req, "", domain.SSHDenyForbidden)
	}
	release, ok := s.gate.Acquire(owner)
	if !ok {
		return s.refuse(req, owner, domain.SSHDenyRateLimited)
	}
	defer release()
	decision := s.authorizer.Authorize(ctx, req)
	if !decision.Allow {
		return s.refuse(req, owner, decision.Reason)
	}
	return s.record(ctx, req, decision)
}

// record spends the open's budgets and writes its row; a refused budget or a
// failed write gives back what was spent and refuses the open.
func (s *Service) record(ctx context.Context, req service.SSHAuthorizeRequest, decision domain.SSHDecision) Opened {
	spent, refusal := s.spendBudgets(ctx, decision)
	if refusal != "" {
		return s.refuse(req, decision.UserID, refusal)
	}
	session, err := s.sessionFor(req, decision)
	if err == nil {
		err = s.store.OpenSession(ctx, session)
	}
	if err != nil {
		log.Printf("ERROR: ssh open: write the session: %v", err)
		s.refund(ctx, spent)
		return s.refuse(req, decision.UserID, domain.SSHDenyUnavailable)
	}
	return Opened{SSHDecision: decision, SessionID: session.ID}
}

func (s *Service) sessionFor(req service.SSHAuthorizeRequest, decision domain.SSHDecision) (Session, error) {
	id, err := s.newID()
	if err != nil {
		return Session{}, err
	}
	return Session{ID: id, KeyID: decision.KeyID, Fingerprint: decision.Fingerprint, UserID: decision.UserID,
		ProjectID: decision.ProjectID, Engine: decision.Engine, Port: decision.InternalPort, ClientIP: req.ClientIP}, nil
}

// budget is one counted window an open spent.
type budget struct {
	key    string
	result ratelimit.Result
}

// spendBudgets counts the open against each budget in turn. The first that is
// full refuses the open, and those already counted are given back, so a
// refusal by one never spends another.
func (s *Service) spendBudgets(ctx context.Context, decision domain.SSHDecision) ([]budget, domain.SSHDenyReason) {
	limits := s.cfg.Limits
	wanted := []struct {
		key   string
		limit int
	}{
		{"ssh-open-key|" + decision.KeyID, limits.PerKey},
		{"ssh-open-user|" + decision.UserID, limits.PerUser},
		{"ssh-open-project|" + decision.ProjectID, limits.PerProject},
		{"ssh-open-all", limits.Total},
	}
	spent := make([]budget, 0, len(wanted))
	for _, want := range wanted {
		result, err := s.counter.Take(ctx, want.key, want.limit, limits.Window)
		if err != nil || !result.Allowed {
			s.refund(ctx, spent)
			if err != nil {
				log.Printf("ERROR: ssh open: count %s: %v", want.key, err)
				return nil, domain.SSHDenyUnavailable
			}
			return nil, domain.SSHDenyRateLimited
		}
		spent = append(spent, budget{key: want.key, result: result})
	}
	return spent, ""
}

// refundTimeout bounds giving budgets back once the caller has gone.
const refundTimeout = 3 * time.Second

// refund gives back what an open spent, even when the bastion gave up on the
// call: a budget left spent would refuse later opens as rate limited.
func (s *Service) refund(ctx context.Context, spent []budget) {
	if len(spent) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refundTimeout)
	defer cancel()
	for _, b := range spent {
		if err := s.counter.Refund(ctx, b.key, b.result.WindowStart); err != nil {
			log.Printf("ERROR: ssh open: refund %s: %v", b.key, err)
		}
	}
}

// refuse counts the refusal in memory, written later by the flush under the
// per-minute cap, and answers it with no address. It never waits on the
// database, so a flood of refusals cannot starve the opens the gate admits.
func (s *Service) refuse(req service.SSHAuthorizeRequest, userID string, reason domain.SSHDenyReason) Opened {
	s.refusals.add(refusalKind{at: s.now().UTC().Truncate(time.Minute), reason: string(reason),
		keyID: req.KeyID, userID: userID, clientIP: req.ClientIP})
	return Opened{SSHDecision: domain.SSHDecision{Reason: reason}}
}

// validAddress is an IP address with no zone.
func validAddress(text string) bool {
	addr, err := netip.ParseAddr(text)
	return err == nil && addr.Zone() == ""
}
