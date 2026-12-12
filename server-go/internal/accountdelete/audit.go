package accountdelete

import (
	"context"
	"encoding/json"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// AuditWriter is the platform audit log.
type AuditWriter interface {
	LogAudit(ctx context.Context, entry *domain.AuditEntry) error
}

// AuditLog writes a deletion's steps to the platform audit log, whose rows carry no foreign key and outlive the account.
type AuditLog struct{ writer AuditWriter }

// NewAuditLog returns the Auditor over the platform audit log.
func NewAuditLog(writer AuditWriter) AuditLog { return AuditLog{writer: writer} }

// Audit writes one row; a failure is logged, never returned: the deletion has already happened.
func (a AuditLog) Audit(ctx context.Context, action, actorID, userID string, details map[string]any) {
	encoded, err := json.Marshal(details)
	if err != nil {
		log.Printf("ERROR: audit %s on %s: %v", action, userID, err)
		return
	}
	now := time.Now().UTC()
	entry := &domain.AuditEntry{UserID: actorID, Action: action, Resource: AuditResource, ResourceID: userID, Details: string(encoded), Timestamp: &now}
	if err := a.writer.LogAudit(context.WithoutCancel(ctx), entry); err != nil {
		log.Printf("ERROR: audit %s on %s: %v", action, userID, err)
	}
}
