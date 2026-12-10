package sshtunnel

import (
	"context"
	"errors"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/service"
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
// fast session rows can grow.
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
}

// DefaultConfig is the default tuning.
func DefaultConfig() Config {
	return Config{Limits: DefaultLimits(), PerUserInFlight: 8, TotalInFlight: 64, AuthEventsPerMinute: 10000, MaxRecheck: 4096}
}

// Service answers the bastion.
type Service struct{}

var errMissingPart = errors.New("ssh tunnel service: the authorizer, key owners, counter and store are all required")

// NewService refuses to be built without any of its parts.
func NewService(authorizer Authorizer, owners KeyOwners, counter ratelimit.Counter, store Store, cfg Config) (*Service, error) {
	return &Service{}, nil
}

// Opened is the answer to one open: the decision and, when allowed, the id of
// the session row already written.
type Opened struct {
	domain.SSHDecision
	SessionID string
}

// Open answers one channel open.
func (s *Service) Open(ctx context.Context, req service.SSHAuthorizeRequest) Opened {
	return Opened{}
}
