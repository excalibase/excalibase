package warmpool

import (
	"context"
	"encoding/json"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/logsafe"
)

// AuditActor is who the audit log says acted: the platform's warm pool.
const AuditActor = "system:warm-pool"

const auditResource = "database"

// StepRecord is one finished action of the pool.
type StepRecord struct {
	Action string
	DB     Database
	Token  int64
	Took   time.Duration
	Err    error
}

// Recorder keeps every sleep and wake: in the audit log and in metrics.
type Recorder interface {
	Step(ctx context.Context, record StepRecord)
}

// AuditLog writes audit entries (the platform store).
type AuditLog interface {
	LogAudit(ctx context.Context, entry *domain.AuditEntry) error
}

// Metrics counts the pool's actions.
type Metrics interface {
	ObserveWarmPoolStep(action string, ok bool, took time.Duration)
}

// AuditRecorder writes each action to the audit log and to metrics. An audit
// write that fails is logged: the action already happened in Kubernetes.
type AuditRecorder struct {
	audit   AuditLog
	metrics Metrics
	now     func() time.Time
}

var _ Recorder = (*AuditRecorder)(nil)

// NewAuditRecorder returns the recorder.
func NewAuditRecorder(audit AuditLog, metrics Metrics, now func() time.Time) *AuditRecorder {
	if now == nil {
		now = time.Now
	}
	return &AuditRecorder{audit: audit, metrics: metrics, now: now}
}

// Step records one action.
func (r *AuditRecorder) Step(ctx context.Context, record StepRecord) {
	if r.metrics != nil {
		r.metrics.ObserveWarmPoolStep(record.Action, record.Err == nil, record.Took)
	}
	if r.audit == nil {
		return
	}
	details := map[string]any{
		"disk": record.DB.Disk().Key(), "leaseToken": record.Token, "tookMs": record.Took.Milliseconds(), "outcome": "ok",
	}
	if record.Err != nil {
		details["outcome"], details["error"] = "failed", record.Err.Error()
	}
	encoded, err := json.Marshal(details)
	if err != nil {
		log.Printf("warm pool: audit details of %s: %v", logsafe.Value(record.DB.ProjectID), err)
		return
	}
	now := r.now()
	entry := &domain.AuditEntry{UserID: AuditActor, Action: "database." + record.Action, Resource: auditResource,
		ResourceID: record.DB.ProjectID, ProjectID: record.DB.ProjectID, Details: string(encoded), Timestamp: &now}
	if err := r.audit.LogAudit(context.WithoutCancel(ctx), entry); err != nil {
		log.Printf("warm pool: audit %s of %s: %v", record.Action, logsafe.Value(record.DB.ProjectID), err)
	}
}
