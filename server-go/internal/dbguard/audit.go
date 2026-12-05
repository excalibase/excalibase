package dbguard

import (
	"context"
	"encoding/json"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/logsafe"
)

// Audit actions the detector writes, beside the administrators' "db_endpoint.ban.add".
const (
	AuditActionBan     = domain.AuditActionDBBanAuto
	AuditActionDryRun  = "db_endpoint.ban.auto.dry_run"
	AuditActionBreaker = "db_endpoint.ban.auto.breaker"

	auditResource  = "db_endpoint"
	outcomeSaved   = "saved"
	outcomeDryRun  = "dry-run"
	outcomeRefused = "refused"
)

// details are what an audit entry says about a ban: the address, why, how many,
// over how long and until when. No log line, user name or query text.
func (d *Detector) details(ban domain.DBEndpointBan, entry candidate, outcome string) map[string]any {
	return map[string]any{
		"cidr": ban.CIDR, "reason": string(ban.Reason), "count": entry.count,
		"windowSeconds": int(d.settings.Window.Seconds()), "expiresAt": ban.ExpiresAt, "outcome": outcome,
	}
}

func (d *Detector) record(ctx context.Context, action, projectID string, details map[string]any, now time.Time) {
	if d.audit == nil {
		return
	}
	encoded, err := json.Marshal(details)
	if err != nil {
		log.Printf("automatic ban: audit details of project %s: %v", logsafe.Value(projectID), err)
		return
	}
	entry := &domain.AuditEntry{UserID: domain.DBBanAutoActor, Action: action, Resource: auditResource,
		ResourceID: projectID, ProjectID: projectID, Details: string(encoded), Timestamp: &now}
	if err := d.audit.LogAudit(ctx, entry); err != nil {
		log.Printf("automatic ban: audit %s of project %s: %v", action, logsafe.Value(projectID), err)
	}
}
