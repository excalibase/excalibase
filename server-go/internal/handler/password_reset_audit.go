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
	// auditDBOldSessionsOpen is a reset whose passwords changed but whose old sessions the primary or a ready copy could not end.
	auditDBOldSessionsOpen = "database.password.old_sessions_open"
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

// auditOldSessionsOpen records a reset that changed the passwords but could not end every old session, never a password.
func (h *ProvisioningHandler) auditOldSessionsOpen(r *http.Request, projectID string) {
	log.Printf("ERROR: reset of %s changed the passwords but left sessions opened with the old ones", safeLog(projectID))
	if h.audit == nil {
		return
	}
	now := time.Now()
	entry := &domain.AuditEntry{UserID: actorID(r), Action: auditDBOldSessionsOpen, Resource: "database",
		ResourceID: projectID, ProjectID: projectID, Details: "{}", IPAddress: clientIP(r), Timestamp: &now}
	if err := h.audit.LogAudit(r.Context(), entry); err != nil {
		log.Printf("ERROR: audit %s on %s: %v", auditDBOldSessionsOpen, safeLog(projectID), err)
	}
}

// auditRotationLeftovers records what a rotation that changed the passwords could not finish.
func (h *ProvisioningHandler) auditRotationLeftovers(r *http.Request, projectID string, creds *domain.CredentialsResponse) {
	if len(creds.StaleReplicas) > 0 || creds.ReplicasUnchecked {
		h.auditStaleReplicas(r, projectID, creds.StaleReplicas, creds.ReplicasUnchecked)
	}
	if creds.OldSessionsOpen {
		h.auditOldSessionsOpen(r, projectID)
	}
}

// writeUncachedJSON answers with passwords shown once: no cache keeps a copy.
func writeUncachedJSON(w http.ResponseWriter, v any) {
	w.Header().Set(cacheControlHeader, cacheNoStore)
	writeJSON(w, v)
}
