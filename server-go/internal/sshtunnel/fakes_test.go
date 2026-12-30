package sshtunnel

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/service"
)

const (
	keyX       = "sshk_00000000000000000000000000000001"
	keyX2      = "sshk_00000000000000000000000000000002"
	keyY       = "sshk_00000000000000000000000000000003"
	userX      = "user-x"
	userY      = "user-y"
	projectP   = "proj-pppppppppp"
	projectQ   = "proj-qqqqqqqqqq"
	clientAddr = "203.0.113.7"
	fpX        = "SHA256:fingerprint-x"
)

var errStoreDown = errors.New("store down")

// decider is an authorizer whose answer the test sets per key and project.
type decider struct {
	mu     sync.Mutex
	owners map[string]string
	refuse map[string]domain.SSHDenyReason
	asked  []service.SSHAuthorizeRequest
	hold   chan struct{}
}

func newDecider() *decider {
	return &decider{owners: map[string]string{keyX: userX, keyX2: userX, keyY: userY}, refuse: map[string]domain.SSHDenyReason{}}
}

func (d *decider) Authorize(_ context.Context, req service.SSHAuthorizeRequest) domain.SSHDecision {
	d.mu.Lock()
	d.asked = append(d.asked, req)
	hold, reason, user := d.hold, d.refuse[req.KeyID+"|"+req.Host], d.owners[req.KeyID]
	d.mu.Unlock()
	if hold != nil {
		<-hold
	}
	if reason != "" {
		return domain.SSHDecision{Reason: reason}
	}
	return domain.SSHDecision{Allow: true, ProjectID: req.Host, Engine: domain.SSHEnginePostgres, InternalHost: "pg-rw.ns.svc.cluster.local",
		InternalPort: req.Port, KeyID: req.KeyID, UserID: user, Fingerprint: fpX}
}

func (d *decider) refuseFrom(keyID, projectID string, reason domain.SSHDenyReason) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.refuse[keyID+"|"+projectID] = reason
}

func (d *decider) calls() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.asked)
}

// KeyOwner makes the decider the key owners too.
func (d *decider) KeyOwner(_ context.Context, keyID string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.owners[keyID], nil
}

type brokenOwners struct{}

func (brokenOwners) KeyOwner(context.Context, string) (string, error) { return "", errStoreDown }

// memStore keeps sessions and events in memory.
type memStore struct {
	mu        sync.Mutex
	sessions  map[string]*SessionState
	closes    map[string]Close
	checked   []string
	events    []AuthEvent
	failOpen  bool
	failRead  bool
	failClose bool
	failMark  bool
	capCalled int
	// owners maps a project to the user who owns its org.
	owners map[string]string
	// scopes records every scope asked for.
	scopes []Scope
	// recorded is the reason of every closure recorded for the long-poll.
	recorded  []string
	suspended map[string]time.Time
	susWrites []map[string]time.Time
	failSusp  bool
}

func newMemStore() *memStore {
	return &memStore{sessions: map[string]*SessionState{}, closes: map[string]Close{}, suspended: map[string]time.Time{}}
}

func (m *memStore) SuspendKeys(_ context.Context, untils map[string]time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failSusp {
		return errStoreDown
	}
	m.susWrites = append(m.susWrites, untils)
	for keyID, until := range untils {
		if until.After(m.suspended[keyID]) {
			m.suspended[keyID] = until
		}
	}
	return nil
}

func (m *memStore) suspendWrites() []map[string]time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]map[string]time.Time(nil), m.susWrites...)
}

func (m *memStore) KeySuspended(_ context.Context, keyID string, now time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failSusp {
		return false, errStoreDown
	}
	return now.Before(m.suspended[keyID]), nil
}

func (m *memStore) suspendedUntil(keyID string) time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.suspended[keyID]
}

func (m *memStore) OpenSession(_ context.Context, session Session) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failOpen {
		return errStoreDown
	}
	m.sessions[session.ID] = &SessionState{Session: session}
	return nil
}

func (m *memStore) Sessions(_ context.Context, ids []string) ([]SessionState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failRead {
		return nil, errStoreDown
	}
	var out []SessionState
	for _, id := range ids {
		if s, ok := m.sessions[id]; ok {
			out = append(out, *s)
		}
	}
	return out, nil
}

func (m *memStore) OpenSessionsIn(_ context.Context, scope Scope) ([]SessionState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.scopes = append(m.scopes, scope)
	if m.failRead {
		return nil, errStoreDown
	}
	var out []SessionState
	for _, s := range m.sessions {
		if (!s.Closed || strings.HasPrefix(m.closes[s.ID].Reason, recheckCloseReason)) && (scope.All || scope.KeyID != "" && s.KeyID == scope.KeyID || scope.UserID != "" && s.UserID == scope.UserID ||
			scope.ProjectID != "" && s.ProjectID == scope.ProjectID || scope.OwnerID != "" && m.owners[s.ProjectID] == scope.OwnerID) {
			out = append(out, *s)
		}
	}
	return out, nil
}

func (m *memStore) MarkChecked(_ context.Context, ids []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failMark {
		return errStoreDown
	}
	m.checked = append(m.checked, ids...)
	return nil
}

func (m *memStore) CloseSessions(_ context.Context, closes []Close) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failClose {
		return errStoreDown
	}
	for _, c := range closes {
		if s, ok := m.sessions[c.SessionID]; ok {
			s.Closed = true
		}
		if _, closed := m.closes[c.SessionID]; !closed {
			m.closes[c.SessionID] = c
		}
	}
	return nil
}

func (m *memStore) CloseAndRecord(_ context.Context, closes []Close, reason string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failClose {
		return nil, errStoreDown
	}
	var closed []string
	for _, c := range closes {
		s, ok := m.sessions[c.SessionID]
		if !ok || s.Closed {
			continue
		}
		s.Closed = true
		m.closes[c.SessionID] = c
		closed = append(closed, c.SessionID)
	}
	if len(closed) > 0 {
		m.recorded = append(m.recorded, reason)
	}
	return closed, nil
}

func (m *memStore) RecordAuthEvents(_ context.Context, events []AuthEvent, perMinute int) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.capCalled = perMinute
	m.events = append(m.events, events...)
	return 0, nil
}

func (m *memStore) sessionCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sessions)
}

func (m *memStore) eventList() []AuthEvent {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.events)
}

// failingCounter cannot count.
type failingCounter struct{}

func (c failingCounter) Peek(ctx context.Context, key string, limit int, window time.Duration) (ratelimit.Result, error) {
	return c.Take(ctx, key, limit, window)
}

func (failingCounter) Take(context.Context, string, int, time.Duration) (ratelimit.Result, error) {
	return ratelimit.Result{}, errStoreDown
}
func (failingCounter) Refund(context.Context, string, time.Time) error { return nil }
func (failingCounter) Clear(context.Context, ...string) error          { return nil }

type rig struct {
	svc     *Service
	decider *decider
	store   *memStore
	edge    *memEdgeStore
}

func newRig(t *testing.T, cfg Config) *rig {
	t.Helper()
	d, store, edge := newDecider(), newMemStore(), newMemEdgeStore()
	svc, err := NewService(d, d, ratelimit.NewMemory(), store, newGuard(t, edge), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return &rig{svc: svc, decider: d, store: store, edge: edge}
}

func openReq(keyID, projectID string) service.SSHAuthorizeRequest {
	return service.SSHAuthorizeRequest{KeyID: keyID, Host: projectID, Port: domain.SSHPortPostgres, ClientIP: clientAddr}
}

func (r *rig) open(keyID, projectID string) Opened {
	return r.svc.Open(context.Background(), openReq(keyID, projectID))
}

// roomy is a config no test limit is near, for tests about something else.
func roomy() Config {
	cfg := DefaultConfig()
	cfg.Limits = Limits{PerKey: 100000, PerUser: 100000, PerProject: 100000, Total: 100000, Window: time.Minute}
	cfg.PerUserInFlight, cfg.TotalInFlight = 2000, 2000
	return cfg
}
