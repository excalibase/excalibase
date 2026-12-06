package handler

import (
	"encoding/json"
	"log"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const (
	auditDBPasswordReset = "database.password.reset"
	// auditDBReplicaCredentialStale is a rotation that left replicas holding the old read-only password.
	auditDBReplicaCredentialStale = "database.replica_credential.stale"
	auditDBReaderLoginCreated     = "database.read_login.create"
	// maxPasswordBodyBytes bounds a reset body: a password and a little JSON.
	maxPasswordBodyBytes = 4 << 10
)

// SetAuditLog records password resets; nil keeps them unrecorded.
func (h *ProvisioningHandler) SetAuditLog(audit auditWriter) { h.audit = audit }

// auditPasswordReset records that a database password was reset and by whom,
// never the password itself.
func (h *ProvisioningHandler) auditPasswordReset(r *http.Request, projectID string, chosen bool) {
	if h.audit == nil {
		return
	}
	details, _ := json.Marshal(map[string]any{"chosen": chosen})
	now := time.Now()
	entry := &domain.AuditEntry{UserID: actorID(r), Action: auditDBPasswordReset, Resource: "database",
		ResourceID: projectID, ProjectID: projectID, Details: string(details), IPAddress: clientIP(r), Timestamp: &now}
	if err := h.audit.LogAudit(r.Context(), entry); err != nil {
		log.Printf("ERROR: audit %s on %s: %v", auditDBPasswordReset, safeLog(projectID), err)
	}
}

// auditReaderLoginCreated records that a read-only login was created and by whom, never its password.
func (h *ProvisioningHandler) auditReaderLoginCreated(r *http.Request, projectID string) {
	if h.audit == nil {
		return
	}
	now := time.Now()
	entry := &domain.AuditEntry{UserID: actorID(r), Action: auditDBReaderLoginCreated, Resource: "database",
		ResourceID: projectID, ProjectID: projectID, Details: `{"role":"excalibase_reader"}`, IPAddress: clientIP(r), Timestamp: &now}
	if err := h.audit.LogAudit(r.Context(), entry); err != nil {
		log.Printf("ERROR: audit %s on %s: %v", auditDBReaderLoginCreated, safeLog(projectID), err)
	}
}

// auditStaleReplicas records the replicas a rotation could not re-file the read-only login for, never a password.
func (h *ProvisioningHandler) auditStaleReplicas(r *http.Request, projectID string, stale []domain.StaleReplica, unchecked bool) {
	log.Printf("ERROR: rotation of %s left read replicas with a stale read-only login: %v (replicas unchecked: %v)", safeLog(projectID), stale, unchecked)
	if h.audit == nil {
		return
	}
	details, _ := json.Marshal(map[string]any{"replicas": stale, "unchecked": unchecked})
	now := time.Now()
	entry := &domain.AuditEntry{UserID: actorID(r), Action: auditDBReplicaCredentialStale, Resource: "database",
		ResourceID: projectID, ProjectID: projectID, Details: string(details), IPAddress: clientIP(r), Timestamp: &now}
	if err := h.audit.LogAudit(r.Context(), entry); err != nil {
		log.Printf("ERROR: audit %s on %s: %v", auditDBReplicaCredentialStale, safeLog(projectID), err)
	}
}
