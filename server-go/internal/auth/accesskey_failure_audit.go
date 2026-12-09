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

// FailedKeyRecorder is told about each access-key attempt that was refused.
// keyID is the presented public ID, empty when the string was not a well-formed key.
type FailedKeyRecorder interface {
	Record(ctx context.Context, keyID, addr string)
}

// AuditSink stores audit entries.
type AuditSink interface {
	LogAudit(ctx context.Context, entry *domain.AuditEntry) error
}

// FailedKeyAuditor writes one audit row per refused key attempt, within a
// budget per network and one overall, so an attacker cannot fill the audit
// table. It never sees the presented secret. A counter that cannot count
// drops the row: the request is refused either way.
type FailedKeyAuditor struct {
	sink       AuditSink
	flags      features.Flags
	perNetwork *ratelimit.Limiter
	overall    *ratelimit.Limiter
	pending    sync.WaitGroup
}

// NewFailedKeyAuditor allows perNetwork rows per address and overall rows in total per window.
func NewFailedKeyAuditor(sink AuditSink, counter ratelimit.Counter, flags features.Flags, perNetwork, overall int, window time.Duration) *FailedKeyAuditor {
	return &FailedKeyAuditor{
		sink:       sink,
		flags:      flags,
		perNetwork: ratelimit.NewLimiter(counter, "access-key-failure-audit", perNetwork, window),
		overall:    ratelimit.NewLimiter(counter, "access-key-failure-audit-all", overall, window),
	}
}

// Record spends the budgets and writes the row in the background, so the
// refusal does not wait on the audit table.
func (a *FailedKeyAuditor) Record(ctx context.Context, keyID, addr string) {
	if !features.Enabled(ctx, a.flags, features.AccessKeys) || !a.withinBudget(ctx, addr) {
		return
	}
	entry := &domain.AuditEntry{
		Action: auditActionKeyAuthFailed, Resource: auditResourceAccessToken, ResourceID: keyID,
		Details: failedKeyDetails, IPAddress: addr,
	}
	a.pending.Add(1)
	go func() {
		defer a.pending.Done()
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), failedKeyAuditTimeout)
		defer cancel()
		if err := a.sink.LogAudit(writeCtx, entry); err != nil {
			log.Printf("WARN: audit %s: %v", auditActionKeyAuthFailed, err)
		}
	}()
}

func (a *FailedKeyAuditor) withinBudget(ctx context.Context, addr string) bool {
	if allowed, err := a.perNetwork.Allow(ctx, addr); err != nil || !allowed {
		return false
	}
	allowed, err := a.overall.Allow(ctx, overallBudgetKey)
	return err == nil && allowed
}

// Wait returns when every row accepted so far has been written or given up on.
func (a *FailedKeyAuditor) Wait() { a.pending.Wait() }
