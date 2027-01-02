package handler

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log"
	"net/http"
	"runtime/debug"
	"slices"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/overbreak"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// The query parameter and the answer keys the cascade uses.
const (
	cascadeParam = "cascade"
	keyMessage   = "message"
	keyDropped   = "dropped"
	keyOrgID     = "orgId"
	keyFailed    = "failed"
)

// SetDetachedRunner replaces how an org delete asked to respond at once is started (tests).
func (h *AdminHandler) SetDetachedRunner(run func(func())) { h.detached = run }

// revokeOutcome is how a cascade ended, ready to be written.
type revokeOutcome struct {
	status  int
	body    map[string]interface{}
	failure string // set when the cascade stopped with an error answer instead of a body
}

// RevokeOrg cascade-deprovisions every project owned by the org, then deletes
// the org row. Used to evict abusive tenants. ?cascade=true is required to
// avoid foot-guns; without it we refuse so operators can't accidentally
// orphan projects.
//
// The work never depends on the request: it runs on a context the caller's
// hang-up cannot cancel. A caller that sends Prefer: respond-async is answered
// 202 once the owner is suspended and reads the outcome from the project list.
// The order is kept with the owner's suspension: when this server stops, FinishOrgDeletes of any server goes on.
func (h *AdminHandler) RevokeOrg(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get(cascadeParam) != "true" {
		httpError(w, "?cascade=true is required to confirm intent", http.StatusBadRequest)
		return
	}
	body, err := decodeAdminDropBody(r)
	reason := cleanAdminReason(body.Reason)
	if err != nil || reason == "" {
		httpError(w, errAdminReasonRequired, http.StatusBadRequest)
		return
	}
	orgID := chi.URLParam(r, iamOrgParam)

	if h.orgStore == nil {
		httpError(w, "org store unavailable", http.StatusServiceUnavailable)
		return
	}
	org, err := h.orgStore.FindOrgByID(r.Context(), orgID)
	if err != nil || org == nil {
		overbreak.NothingRan(w)
		writeReadRefusal(w, err, http.StatusNotFound, "org not found", goneOrg...)
		return
	}
	// One run per org on all servers: a second delete of an org being torn down must not walk its projects again.
	// Taken before the order is written, so that no pass begins before this run.
	finished, mine, err := h.beginOrgDelete(r.Context(), orgID)
	if err != nil {
		log.Printf("ERROR: revoke org %s: claim: %v", orgID, err)
		httpError(w, "the delete could not begin; nothing was deleted, try again", http.StatusServiceUnavailable)
		return
	}
	if !mine {
		writeJSONStatus(w, http.StatusAccepted, map[string]interface{}{keyOrgID: orgID, statusKey: string(domain.StatusDeleting), keyMessage: "the delete of this organisation is already running"})
		return
	}

	// The owner is blocked first and the block stands whatever the teardown
	// does: an org must never be destroyed while its owner can sign in again.
	// Teardown spans the cluster, so it cannot share a database transaction;
	// ordering is what keeps the two from disagreeing.
	ok, ordered := h.suspendOwner(w, r, org, reason)
	if !ok {
		finished()
		return
	}
	run := revokeRun{org: org, reason: reason, userID: extractUserID(r), ip: clientIP(r), ordered: ordered}
	ctx := context.WithoutCancel(r.Context())
	if !prefersRespondAsync(r) {
		defer finished()
		out := h.cascadeOrg(ctx, run)
		writeRevokeOutcome(w, out)
		return
	}
	h.startDetached(func() {
		defer finished()
		out := h.cascadeOrg(ctx, run)
		log.Printf("action=revoke_org org=%s status=%d detached=true", orgID, out.status)
	})
	writeJSONStatus(w, http.StatusAccepted, map[string]interface{}{keyOrgID: orgID, statusKey: string(domain.StatusDeleting)})
}

func (h *AdminHandler) startDetached(f func()) {
	guarded := func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("ERROR: org delete panicked: %v\n%s", r, debug.Stack())
			}
		}()
		f()
	}
	if h.detached != nil {
		h.detached(guarded)
		return
	}
	go guarded()
}

func writeRevokeOutcome(w http.ResponseWriter, out revokeOutcome) {
	if out.failure != "" {
		httpError(w, out.failure, out.status)
		return
	}
	writeJSONStatus(w, out.status, out.body)
}

type revokeRun struct {
	org            *domain.Org
	reason, userID string
	ip             string
	// byPass: no person waits for the answer, and only the end is audited (done). ordered: the order is written down.
	byPass, done, ordered bool
}

// cascadeOrg removes the projects of the org (databases, then the project containers they sat in),
// tells the owner once they are gone and deletes the org row last.
func (h *AdminHandler) cascadeOrg(ctx context.Context, run revokeRun) revokeOutcome {
	orgID := run.org.ID
	dropped, failed, err := h.deprovisionOrgProjects(ctx, run)
	if errors.Is(err, errDeleteStopped) || err != nil && run.ordered && h.orgDeletes != nil {
		return h.deleteStopped(run, dropped, err) // the order stands, so the pass goes on
	}
	if err != nil {
		// Without the project list the cascade cannot know what it would be
		// leaving behind, so nothing is deleted.
		log.Printf("action=revoke_org org=%s status=failed err=%v", orgID, err)
		return revokeOutcome{status: http.StatusInternalServerError, failure: "projects could not be listed; nothing was deleted"}
	}
	if err := h.stillOrdered(ctx, run); err != nil {
		return h.deleteStopped(run, dropped, err)
	}
	left, err := h.provSvc.RemoveOrgContainers(ctx, orgID, idSet(failed))
	if err != nil {
		log.Printf("action=revoke_org org=%s status=failed err=%v", orgID, err)
		return revokeOutcome{status: http.StatusInternalServerError, failure: "the databases are gone but the project list could not be read; delete again to finish"}
	}
	failed = append(failed, left...)

	// The owner is told once the projects are really gone, and before the org
	// row goes: if some drops failed, nothing is sent and the mail stays owed
	// for the revoke that finishes the job. If the mail fails the org row is
	// kept: it is what lets a second revoke find the org, re-claim and send.
	if len(failed) == 0 && run.org.OwnerID != "" && h.suspender != nil {
		if err := h.suspender.NotifyOrgClosed(ctx, run.org.OwnerID, orgID); err != nil {
			log.Printf("ERROR: revoke org %s: closure notice: %v", orgID, err)
			h.noticeRest.Store(orgID, time.Now())
			return h.closureNoticePending(run, dropped, err)
		}
	}

	// Delete org row last — only after all projects are gone, so org listing
	// stays consistent if a project drop fails midway.
	if len(failed) == 0 {
		if err := h.stillOrdered(ctx, run); err != nil {
			return h.deleteStopped(run, dropped, err)
		}
		if err := h.orgStore.DeleteOrg(ctx, orgID); err != nil {
			log.Printf("ERROR: revoke org %s: delete org: %v", orgID, err)
			return revokeOutcome{status: http.StatusInternalServerError, failure: "delete org: " + safeError(err)}
		}
	}

	run.done = len(failed) == 0
	h.auditRevoke(run, fmt.Sprintf("dropped=%d failed=%d slug=%s reason=%q", dropped, len(failed), run.org.Slug, run.reason))
	status := http.StatusOK
	if len(failed) > 0 {
		status = http.StatusMultiStatus
	}
	return revokeOutcome{status: status, body: map[string]interface{}{keyOrgID: orgID, keyDropped: dropped, keyFailed: nonNil(failed)}}
}

// orgDeletePass is who the pass deletes as; the click is audited with the owner's suspension.
const orgDeletePass = "system:org-delete"

// noticeAgainAfter is the pass's rest after a closure mail that failed: one that only seemed to fail is not sent on and on.
const noticeAgainAfter = 10 * time.Minute

var (
	errDeleteStopped = errors.New("the delete stopped")
	// errTakenBack: the owner was released.
	errTakenBack = fmt.Errorf("%w: taken back", errDeleteStopped)
)

// SetOrgDeleteOrders wires where the ordered deletes are read, and the lock that lets one server at a time work on
// one; with none, a delete lives in its request alone.
func (h *AdminHandler) SetOrgDeleteOrders(ordered func(ctx context.Context) ([]string, error), lock func(key int64) storage.LeaderLock) {
	h.orgDeletes, h.orgDeleteLock = ordered, lock
}

// beginOrgDelete makes the caller the only one at the org's delete, until finished. The lock lives on the session all
// standing claims share, so it costs no connection: the projects' own leases need those.
func (h *AdminHandler) beginOrgDelete(ctx context.Context, orgID string) (finished func(), mine bool, err error) {
	if _, running := h.orgCascades.LoadOrStore(orgID, struct{}{}); running {
		return nil, false, nil
	}
	here := func() { h.orgCascades.Delete(orgID) }
	if h.orgDeleteLock == nil {
		return here, true, nil
	}
	key := fnv.New64a()
	_, _ = key.Write([]byte("org-delete:" + orgID)) // the same on every server
	lease, mine, err := h.orgDeleteLock(int64(key.Sum64() &^ (1 << 63))).Acquire(ctx)
	if err != nil || !mine {
		here()
		return nil, false, err
	}
	return func() { _ = lease.Release(context.WithoutCancel(ctx)); here() }, true, nil
}

// stillOrdered is asked before every part that cannot be undone. An org without an owner has no order to ask for. An
// answer that cannot be read stops this run; the order stays.
func (h *AdminHandler) stillOrdered(ctx context.Context, run revokeRun) error {
	if h.orgDeletes == nil || !run.ordered {
		return nil
	}
	if err := h.provSvc.RefuseRemoving(ctx); err != nil {
		return fmt.Errorf("%w: %v", errDeleteStopped, err) // the order may have been taken back since
	}
	ids, err := h.orgDeletes(ctx)
	if err == nil && !slices.Contains(ids, run.org.ID) {
		return errTakenBack
	}
	if err != nil {
		return fmt.Errorf("%w: read the order: %v", errDeleteStopped, err)
	}
	return nil
}

func (h *AdminHandler) deleteStopped(run revokeRun, dropped int, why error) revokeOutcome {
	log.Printf("action=revoke_org org=%s status=stopped dropped=%d err=%v", run.org.ID, dropped, why)
	if !errors.Is(why, errTakenBack) {
		return revokeOutcome{status: http.StatusInternalServerError, failure: "the delete stopped before its end; it goes on by itself"}
	}
	return revokeOutcome{status: http.StatusConflict, failure: fmt.Sprintf("the owner was released, so this delete stopped; %d projects were already deleted", dropped)}
}

// FinishOrgDeletes goes on with every delete staff ordered and no server is at, one after the other.
func (h *AdminHandler) FinishOrgDeletes(ctx context.Context) {
	if h.orgDeletes == nil {
		return
	}
	ids, err := h.orgDeletes(ctx)
	if err != nil {
		log.Printf("ERROR: org deletes: read the orders: %v", err)
		return
	}
	for _, id := range ids {
		if at, resting := h.noticeRest.Load(id); ctx.Err() != nil || resting && time.Since(at.(time.Time)) < noticeAgainAfter {
			continue
		}
		h.finishOrgDelete(ctx, id)
	}
}

func (h *AdminHandler) finishOrgDelete(ctx context.Context, orgID string) {
	release, mine, err := h.beginOrgDelete(ctx, orgID)
	if err != nil || !mine {
		return // a run that is alive, here or on another server
	}
	defer release()
	org, err := h.orgStore.FindOrgByID(ctx, orgID)
	if err != nil || org == nil {
		return
	}
	out := h.cascadeOrg(ctx, revokeRun{org: org, reason: "goes on after its server stopped", userID: orgDeletePass, byPass: true, ordered: true})
	log.Printf("action=revoke_org org=%s status=%d pass=true %s", orgID, out.status, out.failure)
}

func idSet(ids []string) map[string]bool {
	set := make(map[string]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	return set
}

func (h *AdminHandler) auditRevoke(run revokeRun, details string) {
	if h.auditLog == nil || run.byPass && !run.done {
		return
	}
	entry := &domain.AuditEntry{UserID: run.userID, Action: "admin.revoke_org", Resource: "org", ResourceID: run.org.ID, Details: details, IPAddress: run.ip}
	h.auditFireAndForget(&http.Request{}, entry)
}

// closureNoticePending answers a revoke whose projects are gone but whose
// owner is not yet told, either because the send failed or because another
// revoke is sending it. The org is kept so revoking again finishes the job; the
// revoke is audited, as the projects it dropped are gone.
func (h *AdminHandler) closureNoticePending(run revokeRun, dropped int, cause error) revokeOutcome {
	note, message := "not_sent", "organisation closed but the notice email was not sent; revoke again to retry"
	if errors.Is(cause, adminconsole.ErrClosureNoticeInFlight) {
		note, message = "in_flight", "organisation closed; the notice email is being sent by another revoke, revoke again to finish"
	}
	h.auditRevoke(run, fmt.Sprintf("dropped=%d failed=0 slug=%s notice=%s", dropped, run.org.Slug, note))
	return revokeOutcome{status: http.StatusMultiStatus, body: map[string]interface{}{
		keyOrgID:   run.org.ID,
		keyDropped: dropped,
		keyFailed:  []string{},
		keyMessage: message,
	}}
}
