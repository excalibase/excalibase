package handler

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/sdkkeys"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// sdkKeyRevokeBatch is how many pending keys one sweep claims.
const sdkKeyRevokeBatch = 50

var errNoSDKKeyService = errors.New("the auth service is not configured")

// SDKKeyRevokes revokes in excalibase-auth the SDK keys an undo of a change of address took (EXC-988).
// A key leaves the ledger only once auth revoked it or its project is gone; a failure waits on the ledger for the sweep.
type SDKKeyRevokes struct {
	keys   SDKKeyRevoker
	ledger storage.SDKKeyRevokeLedger
	// projects tells a key of a deleted project from one of a project auth does not serve just now.
	projects ProjectFinder
	audit    auditWriter
	now      func() time.Time
}

// NewSDKKeyRevokes revokes through keys, which may be nil when no auth service is configured: every
// key then stays pending.
func NewSDKKeyRevokes(keys SDKKeyRevoker, ledger storage.SDKKeyRevokeLedger, projects ProjectFinder, audit auditWriter) *SDKKeyRevokes {
	return &SDKKeyRevokes{keys: keys, ledger: ledger, projects: projects, audit: audit, now: time.Now}
}

// Revoke tries one key and reports whether it is done with: auth revoked it, or its project is gone.
func (r *SDKKeyRevokes) Revoke(ctx context.Context, made domain.SDKKeyMade) bool {
	err := errNoSDKKeyService
	if r.keys != nil {
		err = r.keys.Revoke(ctx, made.OrgSlug, made.ProjectID, made.KeyID)
	}
	if err == nil {
		r.record(ctx, made)
	}
	if err == nil || r.projectGone(made.ProjectID, err) {
		if err := r.ledger.ForgetRevokedSDKKey(ctx, made); err != nil {
			log.Printf("ERROR: sdk key %d of %s is revoked but stays on the ledger: %v", made.KeyID, safeLog(made.ProjectID), err)
		}
		return true
	}
	log.Printf("ERROR: could not revoke sdk key %d of %s, retrying later: %v", made.KeyID, safeLog(made.ProjectID), err)
	if err := r.ledger.DelaySDKKeyRevoke(ctx, made, r.now()); err != nil {
		log.Printf("ERROR: could not put off the revoke of sdk key %d of %s: %v", made.KeyID, safeLog(made.ProjectID), err)
	}
	return false
}

// projectGone reads auth's "not found" together with the project: auth answers a missing key with success, so
// "not found" is about the project, which may only be restoring.
func (r *SDKKeyRevokes) projectGone(projectID string, err error) bool {
	var refused *sdkkeys.RefusedError
	if !errors.As(err, &refused) || refused.Status != http.StatusNotFound {
		return false
	}
	inst, ferr := r.projects.FindByProjectID(projectID)
	return ferr == nil && inst == nil
}

func (r *SDKKeyRevokes) record(ctx context.Context, made domain.SDKKeyMade) {
	now := r.now()
	entry := &domain.AuditEntry{
		Action: auditActionSDKKeyRevoke, Resource: auditResourceSDKKey, ResourceID: made.ProjectID,
		Details: fmt.Sprintf(`{"keyId":%d}`, made.KeyID), Timestamp: &now,
	}
	if err := r.audit.LogAudit(context.WithoutCancel(ctx), entry); err != nil {
		log.Printf(auditFailureFormat, auditActionSDKKeyRevoke, safeLog(made.ProjectID), err)
	}
}

// Sweep claims the keys whose revoke is due and tries each.
func (r *SDKKeyRevokes) Sweep(ctx context.Context) (revoked, failed int, err error) {
	due, err := r.ledger.ClaimSDKKeyRevokes(ctx, r.now(), sdkKeyRevokeBatch)
	if err != nil {
		return 0, 0, err
	}
	for _, made := range due {
		if r.Revoke(ctx, made) {
			revoked++
		} else {
			failed++
		}
	}
	return revoked, failed, nil
}

// Run sweeps every interval until ctx ends. Claims are leased, so every replica may run it.
func (r *SDKKeyRevokes) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		revoked, failed, err := r.Sweep(ctx)
		if err != nil {
			log.Printf("ERROR: sdk key revoke sweep: %v", err)
		} else if revoked+failed > 0 {
			log.Printf("sdk key revoke sweep: %d revoked, %d still pending", revoked, failed)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
