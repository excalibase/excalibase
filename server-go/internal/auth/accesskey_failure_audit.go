package auth

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
)

const (
	auditActionKeyAuthFailed = "token.auth_failed"
	auditResourceAccessToken = "access_token"
	failedKeyAuditTimeout    = 5 * time.Second
	// failedKeyDetails is the same for every kind of failure, so the audit does
	// not tell a wrong secret from an unknown or revoked key.
	failedKeyDetails = `{"reason":"rejected"}`
	overallBudgetKey = "all"
)

// maxPendingAudits bounds the budget checks and writes in flight for each of
// the two kinds of failure; a failure that finds them all busy is not audited.
const maxPendingAudits = 32

// knownAuditsPerNetwork is how many of the stored-key slots one network may hold at once.
const knownAuditsPerNetwork = 4

// FailedKeyRecorder is told about each access-key attempt that was refused.
// keyID is the presented public ID, empty when the string was not a well-formed
// key. known says a stored key has that ID.
type FailedKeyRecorder interface {
	Record(ctx context.Context, keyID, addr string, known bool)
}

// AuditSink stores audit entries.
type AuditSink interface {
	LogAudit(ctx context.Context, entry *domain.AuditEntry) error
}

// FailedKeyAuditor writes one audit row per refused key attempt. An attempt
// that names a stored key spends that key's own budget. Any other attempt
// spends a budget per network and one overall, so strangers cannot fill the
// audit table or use up the rows that belong to a real key. It never sees the
// presented secret. A counter that cannot count drops the row: the request is
// refused either way.
type FailedKeyAuditor struct {
	sink       AuditSink
	flags      features.Flags
	perKey     *ratelimit.Limiter
	perNetwork *ratelimit.Limiter
	overall    *ratelimit.Limiter
	knownSlots chan struct{}
	otherSlots chan struct{}
	pending    sync.WaitGroup

	mu                sync.Mutex
	perNetworkPending map[string]int
}

// NewFailedKeyAuditor allows perKey rows per stored key, and perNetwork rows per
// address and overall rows in total for the rest, per window.
func NewFailedKeyAuditor(sink AuditSink, counter ratelimit.Counter, flags features.Flags, perKey, perNetwork, overall int, window time.Duration) *FailedKeyAuditor {
	return &FailedKeyAuditor{
		sink:       sink,
		flags:      flags,
		perKey:     ratelimit.NewLimiter(counter, "access-key-failure-audit-key", perKey, window),
		perNetwork: ratelimit.NewLimiter(counter, "access-key-failure-audit", perNetwork, window),
		overall:    ratelimit.NewLimiter(counter, "access-key-failure-audit-all", overall, window),
		knownSlots: make(chan struct{}, maxPendingAudits),
		otherSlots: make(chan struct{}, maxPendingAudits),

		perNetworkPending: map[string]int{},
	}
}

// Record checks the budget and writes the row in the background, so neither
// the refusal nor its timing depends on the counter or the audit table, nor on
// whether the key exists.
func (a *FailedKeyAuditor) Record(ctx context.Context, keyID, addr string, known bool) {
	if !features.Enabled(ctx, a.flags, features.AccessKeys) {
		return
	}
	release, ok := a.acquire(addr, known)
	if !ok {
		return
	}
	entry := &domain.AuditEntry{
		Action: auditActionKeyAuthFailed, Resource: auditResourceAccessToken, ResourceID: keyID,
		Details: failedKeyDetails, IPAddress: addr,
	}
	a.pending.Add(1)
	go func() {
		defer a.pending.Done()
		defer release()
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), failedKeyAuditTimeout)
		defer cancel()
		if !a.withinBudget(writeCtx, keyID, addr, known) {
			return
		}
		if err := a.sink.LogAudit(writeCtx, entry); err != nil {
			log.Printf("WARN: audit %s: %v", auditActionKeyAuthFailed, err)
		}
	}()
}

// acquire takes a slot of the pool for this kind of failure, or reports that
// none is free. A stored key's pool also holds each network to a few slots, so
// one account's own key cannot crowd out the failures on someone else's. The
// returned function gives the slot back.
func (a *FailedKeyAuditor) acquire(addr string, known bool) (func(), bool) {
	if !known {
		return a.takeSlot(a.otherSlots)
	}
	a.mu.Lock()
	if a.perNetworkPending[addr] >= knownAuditsPerNetwork {
		a.mu.Unlock()
		return nil, false
	}
	a.perNetworkPending[addr]++
	a.mu.Unlock()
	release, ok := a.takeSlot(a.knownSlots)
	if !ok {
		a.releaseNetwork(addr)
		return nil, false
	}
	return func() { release(); a.releaseNetwork(addr) }, true
}

func (a *FailedKeyAuditor) takeSlot(slots chan struct{}) (func(), bool) {
	select {
	case slots <- struct{}{}:
		return func() { <-slots }, true
	default:
		return nil, false
	}
}

// releaseNetwork drops one hold, and the entry with the last one, so the map
// never holds more networks than the pool has slots.
func (a *FailedKeyAuditor) releaseNetwork(addr string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.perNetworkPending[addr]--; a.perNetworkPending[addr] <= 0 {
		delete(a.perNetworkPending, addr)
	}
}

func (a *FailedKeyAuditor) withinBudget(ctx context.Context, keyID, addr string, known bool) bool {
	if known {
		allowed, err := a.perKey.Allow(ctx, keyID)
		return err == nil && allowed
	}
	network, err := a.perNetwork.Take(ctx, addr)
	if err != nil || !network.Allowed {
		return false
	}
	allowed, err := a.overall.Allow(ctx, overallBudgetKey)
	if err != nil || !allowed {
		_ = a.perNetwork.Refund(ctx, addr, network)
		return false
	}
	return true
}

// Wait returns when every row accepted so far has been written or given up on.
func (a *FailedKeyAuditor) Wait() { a.pending.Wait() }
