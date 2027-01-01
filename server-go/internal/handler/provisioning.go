package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/orgreport"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/overbreak"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

// backupDisposition renders the deprovision choice as a fixed literal for logs,
// so request-derived data never reaches the log line.
func backupDisposition(opts service.DeprovisionOptions) string {
	switch {
	case opts.DeleteBackups == nil:
		return "unstated"
	case *opts.DeleteBackups:
		return "purge"
	default:
		return "keep"
	}
}

type ProvisioningHandler struct {
	// creates limits attempts per hour (EXC-1131); nil allows all.
	creates   *CreateBudget
	svc       *service.ProvisioningService
	orgStore  storage.OrgStore
	pauseSvc  *service.PauseService // optional; nil → /pause + /resume return 503
	instances storage.InstanceStore
	// homes says which container holds each database, for a list the policies filter; nil refuses such a list.
	homes DatabaseHomes
	// activity supplies lastSeenAt for GET / list; nil → field omitted.
	activity storage.ProjectActivityStore
	// projectMarks are what a project read adds to the stored row (suspended owner, database down).
	projectMarks
	// servingGuard refuses to serve a project whose owner is suspended (EXC-845); nil allows all.
	servingGuard *orgguard.Guard
	// corsStore backs /cors and the corsAllowedOrigins field on /info;
	// nil → /cors returns 503 and /info reports no origins.
	corsStore storage.ProjectCorsStore
	// authSettingsStore backs /auth-settings and the requireEmailVerification
	// + siteUrl fields on /info; nil → /auth-settings returns 503 and /info
	// reports the zero value.
	authSettingsStore storage.ProjectAuthSettingsStore
	// dbEndpoints backs /db-endpoint, the customer's public database
	// endpoint; nil → the surface returns 503 rather than pretending a
	// setting was saved.
	dbEndpoints DBEndpointAPI
	// authOAuth backs end-user OAuth sign-in (EXC-662) behind the authoauth flag.
	authOAuth AuthOAuthDeps
	// authHookDeny is the install's own node and load-balancer ranges, which a hook URL may not name.
	authHookDeny []netip.Prefix
	// audit records password resets; nil → unrecorded.
	audit auditWriter
}

func NewProvisioningHandler(svc *service.ProvisioningService, orgStore storage.OrgStore) *ProvisioningHandler {
	homes, _ := orgStore.(DatabaseHomes) // the platform store is also the read of where each database lives
	return &ProvisioningHandler{svc: svc, orgStore: orgStore, homes: homes}
}

// SetPauseService wires the pause/resume backend. Wired post-construction
// because pauseService depends on backupSvc which is built after provHandler.
func (h *ProvisioningHandler) SetPauseService(s *service.PauseService) { h.pauseSvc = s }

// SetInstanceStore lets the pause handlers look up the post-transition
// state for the response shape.
func (h *ProvisioningHandler) SetInstanceStore(s storage.InstanceStore) { h.instances = s }

// SetAuthSettingsStore wires the per-project auth settings store (EXC-367).
func (h *ProvisioningHandler) SetAuthSettingsStore(s storage.ProjectAuthSettingsStore) {
	h.authSettingsStore = s
}

func (h *ProvisioningHandler) Routes(r chi.Router) {
	r.Get("/", h.ListInstances)
	r.Post("/", h.Provision)
	r.Post("/estimate", h.EstimateCost)
	r.Route("/{projectId}", func(r chi.Router) {
		r.Get("/", h.GetStatus)
		r.Delete("/", h.Delete)
		r.Post("/deletion/cancel", h.CancelDeletion)
		r.Get("/credentials", h.GetCredentials)
		r.Patch("/deletion-protection", h.SetDeletionProtection)
		r.Post("/backups/purge", h.PurgeBackups)
		r.Post("/pause", h.Pause)
		r.Post("/resume", h.Resume)
		r.Post("/upgrade", h.UpgradeMinorVersion)
		r.Get("/cluster", h.GetClusterSettings)
		r.Post("/storage", h.ResizeStorage)
		r.Post("/tier", h.ChangeTier)
		r.Put("/parameters", h.TuneParameters)
	})
}

// writeLifecycleError answers a pause or resume that did not complete.
//
// Pause and resume are observed operations and can take minutes; the request
// stays open for a bounded budget (EXCALIBASE_PAUSE_TIMEOUT). A caller that
// gives up first — or one told the operation did not complete — reads the
// project's state from GET /api/provision/{projectId}, which carries the
// same status, step and reason. That is why no separate job resource was
// introduced: the project row already is the progress record.
//
// An unobserved pause or resume is 409, not 500: the request was well formed
// and nothing failed on the server's side of the contract; the project is in
// a state that has not settled yet, and the same call repeated converges.
func (h *ProvisioningHandler) writeLifecycleError(ctx context.Context, w http.ResponseWriter, projectID string, err error) {
	if writeIfPoolBusy(w, err) {
		return
	}
	if orgguard.IsRefusal(err) {
		writeOrgGuardError(w, err)
		return
	}
	if errors.Is(err, service.ErrPauseUnsupported) {
		httpError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if errors.Is(err, service.ErrNoPodSlots) {
		httpError(w, service.ErrNoPodSlots.Error(), http.StatusServiceUnavailable)
		return
	}
	status := http.StatusInternalServerError
	// A busy project, an unsettled one, and a status that moved under the
	// operation are all "come back in a moment", not server faults.
	if errors.Is(err, service.ErrPauseNotObserved) ||
		errors.Is(err, service.ErrPauseBackupNotCompleted) ||
		errors.Is(err, service.ErrResumeNotObserved) ||
		errors.Is(err, service.ErrDeletionUnderWay) ||
		errors.Is(err, domain.ErrDatabaseDataGone) ||
		errors.Is(err, storage.ErrProjectBusy) ||
		errors.Is(err, storage.ErrProjectStatusChanged) {
		status = http.StatusConflict
	}
	if status == http.StatusInternalServerError {
		log.Printf("ERROR: pause or resume of %s: %v", projectID, err)
	}
	body := map[string]interface{}{"error": lifecycleMessage(err), "status": status}
	if h.instances != nil {
		if inst, _ := h.instances.FindByProjectID(projectID); inst != nil {
			body["projectId"] = inst.ProjectID
			body["status"] = inst.Status
			body["currentStep"] = visibleTo(ctx, inst).CurrentStep
			failure := failureForCaller(ctx, shownFailureReason(inst), "")
			setIfNotEmpty(body, "failureKind", string(failure.Kind))
			setIfNotEmpty(body, "failureMessage", failure.Message)
			setIfNotEmpty(body, "failureReason", domain.ScrubClusterText(failure.Reason, inst.Namespace))
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// Pause stops the project workload after taking a backup. Body:
//
//	{"reason": "manual"}     // optional; defaults to manual
//
// 503 when pause service isn't wired, 400 for a deployment mode with no
// pauser, 404 for missing project, 500 on unexpected failures.
func (h *ProvisioningHandler) Pause(w http.ResponseWriter, r *http.Request) {
	if h.pauseSvc == nil {
		httpError(w, "pause service not configured", http.StatusServiceUnavailable)
		return
	}
	projectID := chi.URLParam(r, "projectId")
	if h.instances != nil {
		if inst, err := h.instances.FindByProjectID(projectID); err != nil || inst == nil {
			overbreak.NothingRan(w)
			writeReadRefusal(w, err, http.StatusNotFound, errProjectNotFound)
			return
		}
	}
	var body struct {
		Reason string `json:"reason"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body.Reason == "" {
		body.Reason = domain.PauseReasonManual
	}
	if body.Reason == service.PauseReasonDeletion {
		httpError(w, errPauseReasonReserved, http.StatusBadRequest)
		return
	}
	if prefersRespondAsync(r) {
		started, err := h.pauseSvc.StartPause(r.Context(), projectID, body.Reason, nil)
		h.writeLifecycleStarted(r.Context(), w, projectID, started, err)
		return
	}
	if err := h.pauseSvc.Pause(r.Context(), projectID, body.Reason); err != nil {
		h.writeLifecycleError(r.Context(), w, projectID, err)
		return
	}
	if h.instances != nil {
		if got, _ := h.instances.FindByProjectID(projectID); got != nil {
			writeJSON(w, map[string]interface{}{
				"projectId": got.ProjectID, "status": got.Status, "pauseReason": got.PauseReason,
			})
			return
		}
	}
	writeJSON(w, map[string]string{"status": "PAUSED"})
}

// Resume restarts a paused project's workload + clears PauseReason.
func (h *ProvisioningHandler) Resume(w http.ResponseWriter, r *http.Request) {
	if h.pauseSvc == nil {
		httpError(w, "pause service not configured", http.StatusServiceUnavailable)
		return
	}
	projectID := chi.URLParam(r, "projectId")
	if h.instances != nil {
		if inst, err := h.instances.FindByProjectID(projectID); err != nil || inst == nil {
			overbreak.NothingRan(w)
			writeReadRefusal(w, err, http.StatusNotFound, errProjectNotFound)
			return
		}
	}
	if prefersRespondAsync(r) {
		started, err := h.pauseSvc.StartResume(r.Context(), projectID, nil)
		h.writeLifecycleStarted(r.Context(), w, projectID, started, err)
		return
	}
	if err := h.pauseSvc.Resume(r.Context(), projectID); err != nil {
		h.writeLifecycleError(r.Context(), w, projectID, err)
		return
	}
	if h.instances != nil {
		if got, _ := h.instances.FindByProjectID(projectID); got != nil {
			writeJSON(w, map[string]interface{}{
				"projectId": got.ProjectID, "status": got.Status,
			})
			return
		}
	}
	writeJSON(w, map[string]string{"status": "ACTIVE"})
}

// writeLifecycleStarted answers a pause or resume started without waiting
// (RFC 7240 respond-async, EXC-473): 202 with the project PAUSING or RESUMING,
// whose status then carries the outcome; 200 when there was nothing to do.
func (h *ProvisioningHandler) writeLifecycleStarted(ctx context.Context, w http.ResponseWriter, projectID string, started bool, err error) {
	if err != nil {
		h.writeLifecycleError(ctx, w, projectID, err)
		return
	}
	body := map[string]interface{}{"projectId": projectID}
	if h.instances != nil {
		if got, _ := h.instances.FindByProjectID(projectID); got != nil {
			body["status"] = got.Status
			body["pauseReason"] = got.PauseReason
		}
	}
	status := http.StatusOK
	if started {
		status = http.StatusAccepted
	}
	writeJSONStatus(w, status, body)
}

func (h *ProvisioningHandler) ListInstances(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())

	// Fail closed when the org store isn't wired: without it we cannot scope
	// instances to the caller's orgs, and returning the unfiltered all-tenant
	// list would leak every tenant's instances. 503 signals a misconfigured
	// deployment rather than silently dumping everything.
	if h.orgStore == nil {
		httpError(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}

	// The list is the caller's own projects, whatever their platform role: a
	// platform admin is a customer of every org but their own, and reaches
	// other customers' projects through the admin console only (EXC-757). This
	// route is mounted behind RequireAuth, so a missing user is a mis-mount.
	if user == nil {
		httpError(w, "authentication required", http.StatusUnauthorized)
		return
	}

	var readErr error
	filtered, err := h.visibleInstances(r.Context(), user.ID, func(orgIDs []string) ([]*domain.DatabaseInstance, error) {
		var all []*domain.DatabaseInstance
		all, readErr = h.svc.InstancesOfOrgs(r.Context(), orgIDs)
		return all, readErr
	})
	if readErr != nil {
		writePublicError(w, readErr, http.StatusInternalServerError)
		return
	}
	if err != nil {
		writeListError(w, err, http.StatusInternalServerError, "failed to list projects")
		return
	}
	if filtered == nil {
		filtered = []*domain.DatabaseInstance{}
	}
	writeJSON(w, h.projectListResponse(r.Context(), filtered))
}

func (h *ProvisioningHandler) Provision(w http.ResponseWriter, r *http.Request) {
	var req domain.ProvisioningRequest
	statedTier, ok := decodeProvisioningRequest(w, r, &req)
	if !ok {
		return
	}

	// Set owner from authenticated user
	user := auth.GetUser(r.Context())
	if user == nil {
		httpError(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	req.OwnerID = user.ID

	// Creating a project needs the create_project right (Owner or Admin) in the TARGET org; a user
	// creating in their own new org is its Owner. platform_admin bypasses.
	if !auth.IsPlatformServicePrincipal(user, auth.GetToken(r.Context())) {
		if req.OrgID == "" || h.orgStore == nil {
			httpError(w, "org is required to create a project", http.StatusBadRequest)
			return
		}
		orgreport.Resolved(r.Context(), req.OrgID)
		if !mayCreateInOrg(w, r, h.orgStore, req.OrgID, user.ID, authz.DatabaseCreate) {
			return
		}
	}
	if !h.confirmStatedTier(w, r, req.OrgID, statedTier) || !h.settleOwnerPassword(w, &req) {
		return
	}

	if !h.creates.Allow(w, r, req.OrgID) {
		return
	}

	// A caller that prefers not to wait (RFC 7240) is answered 202 once the
	// project exists and follows the build through GET /{projectId}.
	async := prefersRespondAsync(r)
	create := h.svc.Provision
	if async {
		create = h.svc.ProvisionInBackground
	}
	resp, err := create(r.Context(), req)
	if err != nil {
		if !writeProjectCreationError(w, err) {
			httpError(w, safeError(err), http.StatusBadRequest)
		}
		return
	}
	if async && resp.Status == domain.StatusProvisioning {
		writeJSONStatus(w, http.StatusAccepted, shownOnce(r.Context(), resp, req.OwnerPassword))
		return
	}
	writeJSON(w, shownOnce(r.Context(), resp, req.OwnerPassword))
}

func (h *ProvisioningHandler) GetStatus(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectId")
	inst, err := h.svc.GetInstance(projectID)
	if err != nil {
		writeReadRefusal(w, err, http.StatusNotFound, safeError(err), service.ErrProjectNotFound)
		return
	}
	view := h.projectResponse(r.Context(), inst)
	view.CanAddDatabase = inst.NoDatabase && domain.IsActive(inst.Status) &&
		custommw.ProjectAccessFromContext(r.Context()).May(authz.DatabaseAddToProject)
	writeJSON(w, view)
}

// errPauseReasonReserved refuses the reason a deletion's own pause is filed under.
const errPauseReasonReserved = "that pause reason is used by the platform only"

// errDeletionStopFailed is the fixed answer when the pause a scheduled
// deletion starts with does not complete; the cause stays in the server log.
const errDeletionStopFailed = "the project could not be stopped for deletion and was not deleted; the apps that were running are being started again; check them, then retry the request"

// codeLastBackupFailed tells a page to offer the delete without a last backup.
const codeLastBackupFailed = "LAST_BACKUP_FAILED"

// writeDeprovisionError separates a refused request — the caller asked for
// something the platform will not do — from a teardown that started and did
// not finish. The latter is a 500 with a fixed message: the underlying cause
// is a cluster/vault detail that belongs in the server log, while the row
// keeps the failing step so an operator can see it through GET.
func writeDeprovisionError(w http.ResponseWriter, err error) {
	if writeIfPoolBusy(w, err) {
		return
	}
	var lastBackup *service.LastBackupError
	switch {
	case errors.Is(err, service.ErrProjectNotFound):
		httpError(w, "project not found", http.StatusNotFound)
	case errors.Is(err, service.ErrBackupPurgeNotConfigured):
		httpError(w, safeError(err), http.StatusBadRequest)
	case errors.Is(err, service.ErrDeletionProtected):
		httpError(w, safeError(err), http.StatusBadRequest)
	case errors.Is(err, service.ErrProjectOperationRunning), errors.Is(err, storage.ErrProjectStatusChanged):
		httpError(w, safeError(err), http.StatusConflict)
	case errors.Is(err, service.ErrSourceHasReplicas), errors.Is(err, service.ErrDatabaseHoldsProjectApps), errors.Is(err, service.ErrDatabaseHoldsApps), errors.Is(err, service.ErrDatabasesChanged):
		httpError(w, err.Error(), http.StatusConflict)
	case errors.Is(err, service.ErrReplicaStoreUnsupported):
		httpError(w, err.Error(), http.StatusServiceUnavailable)
	case errors.Is(err, service.ErrDeletionGraceUnavailable):
		httpError(w, safeError(err), http.StatusServiceUnavailable)
	case errors.As(err, &lastBackup):
		writeJSONStatus(w, http.StatusConflict, map[string]interface{}{"error": lastBackup.Text, "code": codeLastBackupFailed})
	case errors.Is(err, service.ErrDeletionStopFailed):
		overbreak.Keep(w)
		httpError(w, errDeletionStopFailed, http.StatusInternalServerError)
	case errors.Is(err, storage.ErrProjectBusy):
		httpError(w, "project is busy: "+busyState(err)+"; retry when it settles", http.StatusConflict)
	case errors.Is(err, storage.ErrBackupPurgeAlreadyConfirmed):
		httpError(w, "this deletion was already confirmed to delete the project's backups and cannot be changed to keep them",
			http.StatusConflict)
	default:
		httpError(w, "deletion did not complete; the project remains in DELETING — retry the request",
			http.StatusInternalServerError)
	}
}

// PurgeBackups retries the backup deletion of a project whose deprovision
// left it in BACKUPS_PENDING_DELETE and then finishes the deprovision. 409 for
// a live or busy project, 404 when the row is gone (nothing left to retry),
// 503 when no purger is wired.
func (h *ProvisioningHandler) PurgeBackups(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectId")
	deleted, err := h.svc.PurgeBackups(r.Context(), projectID)
	switch {
	case writeIfPoolBusy(w, err):
	case errors.Is(err, service.ErrProjectNotFound):
		httpError(w, safeError(err), http.StatusNotFound)
	case errors.Is(err, service.ErrBackupsNotPendingDelete), errors.Is(err, service.ErrProjectOperationRunning):
		httpError(w, safeError(err), http.StatusConflict)
	case errors.Is(err, service.ErrBackupPurgeNotConfigured):
		httpError(w, safeError(err), http.StatusServiceUnavailable)
	case err != nil:
		log.Printf("action=purge_backups project=%s status=failed err=%v", projectID, err)
		httpError(w, "the purge did not finish; the project stays and the rest is tried again later", http.StatusInternalServerError)
	default:
		writeJSON(w, map[string]interface{}{"projectId": projectID, "status": "purged", "deletedObjects": deleted})
	}
}

// busyState names the state that made the project busy, taken from the fixed
// set of statuses the platform writes — never from the error text, so nothing
// request-derived reaches the response.
func busyState(err error) string {
	if strings.Contains(err.Error(), domain.StatusProvisioning) {
		return domain.StatusProvisioning
	}
	return "an operation in progress"
}

func (h *ProvisioningHandler) GetCredentials(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectId")
	creds, err := h.svc.GetCredentials(r.Context(), projectID)
	if errors.Is(err, service.ErrProjectDeleting) || errors.Is(err, service.ErrProjectRestoring) {
		httpError(w, safeError(err), http.StatusConflict)
		return
	}
	if errors.Is(err, service.ErrOwnerCredentialUnavailable) {
		log.Printf("credentials for %s: %v", projectID, err)
		httpError(w, service.ErrOwnerCredentialUnavailable.Error(), http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		writeReadRefusal(w, err, http.StatusNotFound, safeError(err), service.ErrProjectNotFound, domain.ErrNoDatabase)
		return
	}
	writeJSON(w, creds)
}

func (h *ProvisioningHandler) SetDeletionProtection(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectId")
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Enabled == nil {
		httpError(w, `body must be {"enabled": true|false}`, http.StatusBadRequest)
		return
	}
	if err := h.svc.SetDeletionProtection(projectID, *body.Enabled); err != nil {
		if writeIfPoolBusy(w, err) {
			return
		}
		status := http.StatusBadRequest
		if errors.Is(err, service.ErrScheduledForDeletion) || errors.Is(err, service.ErrDeletionBegun) || errors.Is(err, storage.ErrProjectStatusChanged) ||
			errors.Is(err, storage.ErrProjectBusy) {
			status = http.StatusConflict
		}
		httpError(w, safeError(err), status)
		return
	}
	writeJSON(w, map[string]interface{}{"projectId": projectID, "deletionProtection": *body.Enabled})
}

func (h *ProvisioningHandler) EstimateCost(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Tier domain.TierType `json:"tier"`
	}
	json.NewDecoder(r.Body).Decode(&req)

	// Simple cost estimation
	costs := map[domain.TierType]float64{
		domain.Free:       0,
		domain.Standard:   49.99,
		domain.Enterprise: 199.99,
	}
	cost := costs[req.Tier]
	writeJSON(w, domain.CostEstimation{
		Tier:           req.Tier,
		MonthlyCostUSD: cost,
		Breakdown: map[string]float64{
			"compute": cost * 0.6,
			"storage": cost * 0.3,
			"backup":  cost * 0.1,
		},
	})
}

// logRanges are the Logs page's time ranges: how far back stored logs are searched.
var logRanges = map[string]time.Duration{
	"1h": time.Hour, "6h": 6 * time.Hour, "24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour,
}

// logSearchParams are the parameters GetLogs reads; any other is refused (EXC-641).
// The log search parameters: how many lines, and how far back.
const (
	linesParam = "lines"
	sinceParam = "since"
)

var logSearchParams = map[string]bool{linesParam: true, "q": true, sinceParam: true, "after": true}

// GetLogs answers the project's database log lines: the last ?lines (100),
// those containing ?q (any case) within ?since (1h, 6h, 24h or 7d; 1h), for a
// live-tail poll only from ?after (Unix ms, its last line), no
// further back than the project's plan keeps logs.
func (h *ProvisioningHandler) GetLogs(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectId")
	query := r.URL.Query()
	for name := range query {
		if !logSearchParams[name] {
			if len(name) > 64 {
				name = name[:64]
			}
			httpError(w, fmt.Sprintf("unknown parameter %q: the log search takes lines, q, since and after", name), http.StatusBadRequest)
			return
		}
	}
	lines := 100
	if l := query.Get(linesParam); l != "" {
		if v, err := strconv.Atoi(l); err == nil {
			lines = v
		}
	}
	since := logRanges["1h"]
	if v := query.Get(sinceParam); v != "" {
		var ok bool
		if since, ok = logRanges[v]; !ok {
			httpError(w, "since must be 1h, 6h, 24h or 7d", http.StatusBadRequest)
			return
		}
	}
	var after time.Time
	if v := query.Get("after"); v != "" {
		ms, err := strconv.ParseInt(v, 10, 64)
		if err != nil || ms <= 0 {
			httpError(w, "after must be a time in Unix milliseconds", http.StatusBadRequest)
			return
		}
		after = time.UnixMilli(ms)
	}
	page, err := h.svc.SearchProjectLogs(r.Context(), projectID, service.LogSearch{Lines: lines, Term: query.Get("q"), Since: since, After: after})
	if errors.Is(err, service.ErrInvalidLogSearch) {
		httpError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if errors.Is(err, service.ErrLogsNotOffered) {
		writeJSON(w, map[string]any{"logs": "", "notOffered": service.ErrLogsNotOffered.Error()})
		return
	}
	if errors.Is(err, service.ErrLogsUnavailable) {
		httpError(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		writePublicError(w, err, http.StatusInternalServerError)
		return
	}
	writeJSON(w, logsResponse(page))
}

// logsResponse names how long the project's logs are kept only when its plan decides it (EXC-659).
func logsResponse(page service.LogPage) map[string]any {
	resp := map[string]any{"logs": page.Lines}
	if page.KeptFor > 0 {
		resp["retentionHours"] = int(page.KeptFor / time.Hour)
	}
	return resp
}

func (h *ProvisioningHandler) RotateCredentials(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectId")
	var body struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxPasswordBodyBytes)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		httpError(w, errInvalidRequestBody, http.StatusBadRequest)
		return
	}
	creds, err := h.svc.RotateCredentialsTo(r.Context(), projectID, body.Password)
	if errors.Is(err, service.ErrWeakDatabasePassword) {
		httpError(w, safeError(err), http.StatusBadRequest)
		return
	}
	if errors.Is(err, service.ErrResetUnfinished) || errors.Is(err, service.ErrCopiesNotReady) {
		httpError(w, err.Error(), http.StatusConflict)
		return
	}
	if err != nil {
		if writeIfPoolBusy(w, err) {
			return
		}
		log.Printf("rotate credentials of %s: %v", projectID, err)
		writePublicError(w, err, unavailableOr(err, unsettledOr(err, http.StatusInternalServerError)))
		return
	}
	h.auditPasswordReset(r, projectID, body.Password != "")
	h.auditRotationLeftovers(r, projectID, creds)
	writeUncachedJSON(w, creds)
}

func (h *ProvisioningHandler) GetMaintenanceWindow(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectId")
	cfg, err := h.svc.GetMaintenanceWindow(projectID)
	if err != nil {
		writeReadRefusal(w, err, http.StatusNotFound, safeError(err), service.ErrProjectNotFound)
		return
	}
	writeJSON(w, cfg)
}

// GetProjectInfo returns a flat project + org metadata blob used by the
// auth service at JWT-mint time so support staff can search by display
// names in dashboards/logs. Defers all data lookup to the service/store
// layers — no business logic here.
func (h *ProvisioningHandler) GetProjectInfo(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectId")
	if !isValidID(projectID) {
		httpError(w, "invalid projectId", http.StatusBadRequest)
		return
	}

	inst, err := awaited(r.Context(), func(context.Context) (*domain.DatabaseInstance, error) {
		return h.svc.GetInstance(projectID)
	})
	if err != nil {
		writeReadRefusal(w, err, http.StatusNotFound, safeError(err), service.ErrProjectNotFound)
		return
	}
	// The data plane mints JWTs and routes traffic from this payload. A
	// project it may not serve — under teardown, or restored but not yet
	// confirmed — reads the same as an unknown one.
	if domain.IsNotServable(inst.Status) {
		if !h.answerInfoDownState(w, r, inst) {
			httpError(w, "project not found", http.StatusNotFound)
		}
		return
	}
	// A suspended owner's project reads as unknown too, so the auth service
	// and the engine stop serving it instead of keeping their cached copy. A
	// 404 is what they act on; a 403 would only be logged as a failed refresh.
	if h.refuseSuspendedProject(w, r, inst.ProjectID) {
		return
	}

	org, ok := h.resolveInfoOrg(w, r, inst.OrgID)
	if !ok {
		return
	}

	info, err := awaited(r.Context(), func(ctx context.Context) (domain.ProjectInfo, error) {
		return h.infoSettings(ctx, inst.ProjectID, org.Slug)
	})
	if err != nil {
		writeNotJudged(w, err)
		return
	}
	info.ProjectID = inst.ProjectID
	info.ProjectName = inst.ProjectName
	info.OrgID = inst.OrgID
	info.OrgSlug = org.Slug
	info.OrgName = org.Name
	info.RealtimeAutoEnable = true // v1: hardcoded; per-project override is a future column on instances

	writeJSON(w, info)
}

// infoSettings reads the per-project settings /info carries. Each read failure
// names what is unavailable, answered as a 503 so the auth service and the
// data plane keep their last good copy rather than a wrong default.
func (h *ProvisioningHandler) infoSettings(ctx context.Context, projectID, orgSlug string) (domain.ProjectInfo, error) {
	authSettings, err := h.authSettingsForInfo(ctx, projectID)
	if err != nil {
		return domain.ProjectInfo{}, fmt.Errorf("auth settings unavailable: %w", err)
	}
	corsOrigins, err := h.corsOriginsForInfo(ctx, projectID)
	if err != nil {
		return domain.ProjectInfo{}, fmt.Errorf("cors allowlist unavailable: %w", err)
	}
	signIn, err := h.signInForInfo(ctx, projectID)
	if err != nil {
		return domain.ProjectInfo{}, fmt.Errorf("auth sign-in settings unavailable: %w", err)
	}
	oauth, err := h.authOAuthForInfo(ctx, signIn, projectID, orgSlug)
	if err != nil {
		return domain.ProjectInfo{}, fmt.Errorf("auth sign-in settings unavailable: %w", err)
	}
	hooks, err := h.authHooksForInfo(ctx, projectID)
	if err != nil {
		return domain.ProjectInfo{}, fmt.Errorf("auth hooks unavailable: %w", err)
	}
	mfa, mfaFingerprint, err := h.mfaForInfo(ctx, projectID)
	if err != nil {
		return domain.ProjectInfo{}, fmt.Errorf("auth mfa settings unavailable: %w", err)
	}
	return domain.ProjectInfo{
		CorsAllowedOrigins:       corsOrigins,
		RequireEmailVerification: authSettings.RequireEmailVerification,
		SiteURL:                  authSettings.SiteURL,
		AllowNewUsers:            signIn.AllowNewUsers,
		ProjectOAuthInfo:         oauth,
		UserAPIEnabled:           h.userAPIForInfo(ctx),
		StableSubject:            h.stableSubjectForInfo(ctx),
		AuthHooks:                hooks,
		MFAEnabled:               mfa,
		MFAKeyFingerprint:        mfaFingerprint,
	}, nil
}

func setIfNotEmpty(body map[string]interface{}, key, value string) {
	if value != "" {
		body[key] = value
	}
}

// lifecycleUnexpected is what a pause or resume that failed in a way we have
// no sentence for tells the caller; the cause is in the server log.
const lifecycleUnexpected = "the operation could not be completed; try again, and if it keeps failing tell us"

// lifecycleSentinels are the pause and resume outcomes whose own words are
// meant for the caller.
var lifecycleSentinels = []error{
	service.ErrProjectOperationRunning, service.ErrPauseRetrying, service.ErrResumeRetrying, service.ErrPauseNotObserved, service.ErrPauseBackupNotCompleted, service.ErrResumeNotObserved, service.ErrDeletionUnderWay,
	storage.ErrProjectBusy, storage.ErrProjectStatusChanged, domain.ErrDatabaseDataGone,
}

// lifecycleMessage is the caller's sentence for a pause or resume error:
// the sentinel's own words, never text wrapped around it.
func lifecycleMessage(err error) string {
	if _, named := service.WithoutEventReason(err.Error()); named && ownSentence(err.Error()) != "" {
		return err.Error()
	}
	for _, sentinel := range lifecycleSentinels {
		if errors.Is(err, sentinel) {
			return sentinel.Error()
		}
	}
	return lifecycleUnexpected
}
