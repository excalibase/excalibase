package handler

import (
	"encoding/json"
	"errors"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
	"log"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

type BackupHandler struct {
	// creates limits attempts per hour (EXC-1131); nil allows all.
	creates      *CreateBudget
	svc          *service.BackupService
	scheduler    *service.BackupScheduler     // optional; nil disables /schedule routes
	orchestrator *service.RestoreOrchestrator // optional; nil → restore is synchronous
	// documentDBEnabled is whether this installation runs DocumentDB (EXC-394).
	documentDBEnabled bool
	// audit records started copies (EXC-667); nil records nothing.
	audit auditWriter
	// hosted refuses schedule changes: the plan fixes them (EXC-1045, EXC-1074). A self-hosted install sets its own.
	hosted bool
}

func NewBackupHandler(svc *service.BackupService) *BackupHandler {
	return &BackupHandler{svc: svc}
}

// SetScheduler wires the scheduler so the /schedule routes can write
// to the persistent store + the running cron. Wired post-construction
// because the scheduler isn't available at handler init time.
func (h *BackupHandler) SetScheduler(s *service.BackupScheduler) { h.scheduler = s }

// SetRestoreOrchestrator wires the async restore pipeline. When set,
// /restore returns RUNNING immediately + a job id; callers poll via
// GET /restore/{jobId}. When nil, /restore behaves as it did pre-Phase
// 3 — synchronous, returns the response shape from BackupAdapter.Restore.
func (h *BackupHandler) SetRestoreOrchestrator(o *service.RestoreOrchestrator) { h.orchestrator = o }

// SetDocumentDBEnabled records whether this installation runs DocumentDB, so a
// DocumentDB project's restore is refused where its cluster could not start.
func (h *BackupHandler) SetDocumentDBEnabled(enabled bool) { h.documentDBEnabled = enabled }

// DocumentDBEnabled reports whether this installation runs DocumentDB.
func (h *BackupHandler) DocumentDBEnabled() bool { return h.documentDBEnabled }

// SetHosted marks the hosted platform, where the backup schedule is the plan's and cannot be changed.
func (h *BackupHandler) SetHosted(hosted bool) { h.hosted = hosted }

// Hosted reports whether schedule changes are refused.
func (h *BackupHandler) Hosted() bool { return h.hosted }

// Service exposes the underlying BackupService so the platform can
// share it across HTTP handlers and the scheduler.
func (h *BackupHandler) Service() *service.BackupService { return h.svc }

func (h *BackupHandler) Routes(r chi.Router) {
	r.Post("/trigger", h.TriggerBackup)
	r.Get("/list", h.ListBackups)
	r.Post("/restore", h.Restore)
	r.Get("/restore/{jobId}", h.GetRestoreJob)
	r.Get("/wal-lag", h.GetWalLag)
	r.Post("/schedule", h.UpsertSchedule)
	r.Delete("/schedule", h.DeleteSchedule)
}

func (h *BackupHandler) TriggerBackup(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectId")
	result, err := h.svc.TriggerRequestedBackup(r.Context(), projectID)
	if writeIfNoBackupRoom(w, err) {
		return
	}
	if errors.Is(err, service.ErrBackupsNotConfigured) {
		httpError(w, err.Error(), http.StatusConflict)
		return
	}
	if err != nil {
		writeBackupFailure(w, err)
		return
	}
	writeJSON(w, shownBackup(result))
}

// writeBackupFailure answers a backup that was not taken: a conflict when the customer's own event stops it.
func writeBackupFailure(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	var event *service.MySQLEventRefusal
	if errors.As(err, &event) {
		status = http.StatusConflict
	}
	writePublicError(w, err, status)
}

func (h *BackupHandler) ListBackups(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectId")
	backups, err := h.svc.ListBackups(projectID)
	if err != nil {
		writePublicError(w, err, http.StatusInternalServerError)
		return
	}
	// Frontend expects { backups: [], backupEnabled, schedule, retentionDays }
	inst, _ := h.svc.GetInstance(projectID)
	backupEnabled := false
	schedule := ""
	retentionDays := 0
	if inst != nil {
		if inst.BackupEnabled != nil {
			backupEnabled = *inst.BackupEnabled
		}
		schedule = inst.BackupSchedule
		if inst.BackupRetentionDays != nil {
			retentionDays = *inst.BackupRetentionDays
		}
	}
	body := map[string]interface{}{
		"backups":       shownBackups(backups),
		"backupEnabled": backupEnabled,
		"schedule":      schedule,
		"retentionDays": retentionDays,
	}
	if inst != nil {
		window, err := h.svc.RestoreWindow(r.Context(), projectID)
		if err != nil {
			writePublicError(w, err, http.StatusInternalServerError)
			return
		}
		if window != nil {
			body["restoreWindow"] = window
		}
		// Said only when it is overdue: a standing that cannot be read is logged, not guessed.
		if standing, err := h.svc.Standing(r.Context(), inst); err != nil {
			log.Printf("backup list %s: backup standing: %v", projectID, err)
		} else if standing == service.BackupOverdue {
			body["backupStanding"] = string(standing)
		}
		// What a restore with nothing chosen goes back to; null when no backup completed, absent when it could not be read.
		if point, err := h.svc.LatestRestorePoint(r.Context(), projectID); err != nil {
			log.Printf("backup list %s: latest restore point: %v", projectID, err)
		} else if point != nil {
			body["latestBackup"] = map[string]string{"id": domain.ShownBackupID(point.ID), "at": backupInstant(*point)}
		} else {
			body["latestBackup"] = nil
		}
	}
	writeJSON(w, body)
}

// writeRestoreTargetError answers a target the project's backups cannot
// reach with what they can.
func writeRestoreTargetError(w http.ResponseWriter, err error) {
	if errors.Is(err, service.ErrRestoreTargetInvalid) {
		httpError(w, err.Error(), http.StatusBadRequest)
		return
	}
	log.Printf("restore: check the target: %v", err)
	writePublicError(w, err, http.StatusInternalServerError)
}

func (h *BackupHandler) Restore(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectId")
	var req domain.RestoreRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		if errors.Is(err, domain.ErrTargetTimeFormat) {
			httpError(w, domain.ErrTargetTimeFormat.Error(), http.StatusBadRequest)
			return
		}
		httpError(w, "invalid request", http.StatusBadRequest)
		return
	}
	if err := req.Validate(); err != nil {
		httpError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !req.InPlace() {
		req.NewProjectName, _ = domain.NormalizeProjectName(req.NewProjectName)
	}
	inst, err := h.svc.GetInstance(projectID)
	if err != nil {
		// A store that cannot be read is not an answer about the project.
		log.Printf("restore: read source project: %v", err)
		httpError(w, "could not read the project", http.StatusServiceUnavailable)
		return
	}
	if inst == nil {
		httpError(w, "project not found", http.StatusNotFound)
		return
	}
	if inst.DBType == domain.MySQL {
		req.BackupID = domain.FiledBackupID(req.BackupID, k8s.MySQLBackupCronJobName(inst.Infra))
	}
	if inst.DocumentDB && !h.documentDBEnabled {
		httpError(w, service.ErrDocumentDBNotInstalled.Error(), http.StatusConflict)
		return
	}
	if err := h.svc.CheckRestoreTarget(r.Context(), inst, req); err != nil {
		writeRestoreTargetError(w, err)
		return
	}
	if req.InPlace() {
		h.restoreInPlace(w, r, inst, req)
		return
	}
	h.restoreIntoNewProject(w, r, inst, req)
}

// pinLatest names the backup a restore with nothing chosen goes back to,
// answering the caller itself when there is none.
func (h *BackupHandler) pinLatest(w http.ResponseWriter, r *http.Request, inst *domain.DatabaseInstance, req domain.RestoreRequest) (domain.RestoreRequest, bool) {
	if inst.BackupEnabled == nil || !*inst.BackupEnabled {
		return req, true // refused further on, in its own words
	}
	pinned, err := h.svc.PinLatestBackup(r.Context(), inst, req)
	switch {
	case err == nil:
		return pinned, true
	case errors.Is(err, service.ErrNoCompletedBackup):
		httpError(w, err.Error(), http.StatusConflict)
	default:
		log.Printf("restore: find the latest backup: %v", err)
		writePublicError(w, err, http.StatusInternalServerError)
	}
	return req, false
}

func (h *BackupHandler) restoreIntoNewProject(w http.ResponseWriter, r *http.Request, inst *domain.DatabaseInstance, req domain.RestoreRequest) {
	projectID := inst.ProjectID
	// A restore creates a project, so the organisation must have a slot for
	// it. Asked here as well as in the service so an async restore is refused
	// at submission rather than by a job that fails minutes later.
	if err := h.svc.EnsureOrgProjectCapacity(r.Context(), inst); err != nil {
		h.writeRestoreCapacityError(w, inst, err)
		return
	}
	// The restored project's id is generated here, before anything is
	// created, so a caller can never name an existing project as the target
	// and have it repointed (EXC-415). The client learns the id from the
	// restore job / response.
	targetID, err := h.svc.AllocateProjectID()
	if err != nil {
		httpError(w, "could not allocate a project id for the restore", http.StatusServiceUnavailable)
		return
	}
	req.TargetProjectID = targetID
	req, ok := h.pinLatest(w, r, inst, req)
	if !ok || !h.creates.Allow(w, r, inst.OrgID) {
		return
	}

	if h.orchestrator != nil {
		// Async path: orchestrator returns RUNNING immediately. The
		// caller polls /restore/{jobId} for status.
		h.startRestoreJob(w, r, inst, req)
		return
	}
	resp, err := h.svc.RestoreFromBackup(r.Context(), projectID, req)
	if err != nil {
		if !writeProjectCreationError(w, err) {
			writePublicError(w, err, http.StatusInternalServerError)
		}
		return
	}
	writeJSON(w, customerProvisioning(r.Context(), resp))
}

// restoreLimitCode marks a copy refused for want of a project slot, which an
// in-place restore does not need.
const restoreLimitCode = "project_limit_reached"

// writeRestoreCapacityError answers a copy the organisation's plan cannot
// take. At the project limit the caller is told the restore it can do.
func (h *BackupHandler) writeRestoreCapacityError(w http.ResponseWriter, inst *domain.DatabaseInstance, err error) {
	var limit *service.OrgProjectLimitError
	switch {
	case errors.As(err, &limit) && h.svc.SupportsInPlaceRestoreFor(inst):
		writeJSONStatus(w, http.StatusConflict, map[string]any{
			"error": limit.Error() + "; restore into this project instead, which replaces its current data",
			"code":  restoreLimitCode, "status": http.StatusConflict,
		})
	case errors.Is(err, service.ErrRestoreDiskAbovePlan), errors.Is(err, storagebudget.ErrExceeded):
		httpError(w, safeError(err), http.StatusConflict)
	case !writeProjectCreationError(w, err):
		writePublicError(w, err, http.StatusInternalServerError)
	}
}

// restoreInPlace replaces the project's own database. It needs no project
// slot: the project keeps its id and everything attached to it.
func (h *BackupHandler) restoreInPlace(w http.ResponseWriter, r *http.Request, inst *domain.DatabaseInstance, req domain.RestoreRequest) {
	if refusal := inPlaceRefusal(h.svc, inst); refusal != nil {
		status := http.StatusConflict
		if errors.Is(refusal, service.ErrProjectStoreUnavailable) || errors.Is(refusal, service.ErrReplicaStoreUnsupported) {
			status = http.StatusServiceUnavailable
		}
		httpError(w, refusal.Error(), status)
		return
	}
	if err := h.svc.RefuseReplacing(r.Context()); err != nil {
		writeIfPoolBusy(w, err)
		return
	}
	// Only a running database is backed up before it is replaced.
	if inst.Status == string(domain.StatusActive) {
		if err := h.svc.RequireRestoreBackupRoom(r.Context(), inst); err != nil {
			if !writeIfNoBackupRoom(w, err) {
				writePublicError(w, err, http.StatusInternalServerError)
			}
			return
		}
	}
	req.TargetProjectID = inst.ProjectID
	// Left to the platform, "latest" is the newest backup that has completed
	// now: decided here, before any job or safety backup exists.
	req, ok := h.pinLatest(w, r, inst, req)
	if !ok {
		return
	}
	if err := h.svc.CheckInPlaceRestorePoint(r.Context(), inst.ProjectID, req); err != nil {
		if errors.Is(err, service.ErrRestorePointBeforeMajorUpgrade) {
			httpError(w, err.Error(), http.StatusConflict)
			return
		}
		if !writeIfCountFailed(w, err) {
			httpError(w, safeError(err), http.StatusBadRequest)
		}
		return
	}
	if h.orchestrator != nil {
		h.startRestoreJob(w, r, inst, req)
		return
	}
	if err := h.svc.RestoreInPlace(r.Context(), inst.ProjectID, req); err != nil {
		log.Printf("restore %s in place: %v", inst.ProjectID, err)
		if writeIfPoolBusy(w, err) {
			return
		}
		httpError(w, inPlaceFailureMessage(err), http.StatusConflict)
		return
	}
	writeJSON(w, map[string]any{"projectId": inst.ProjectID, "mode": domain.RestoreModeInPlace, "status": domain.RestoreStatusCompleted})
}

// inPlaceRefusal is why the project cannot be replaced from its backups now,
// or nil.
func inPlaceRefusal(svc *service.BackupService, inst *domain.DatabaseInstance) error {
	if err := svc.ReplicaRestoreRefusal(inst); err != nil {
		return err
	}
	switch {
	case !svc.SupportsInPlaceRestoreFor(inst):
		return service.ErrInPlaceRestoreUnsupported
	case inst.BackupEnabled == nil || !*inst.BackupEnabled:
		return service.ErrInPlaceNoBackups
	case inst.Status == string(domain.StatusActive):
		return nil
	case inst.Status == string(domain.StatusRestoring) && inst.CurrentStep == domain.RestoreStepRestoreStopped:
		return nil
	}
	return service.ErrProjectNotRestorable
}

func inPlaceFailureMessage(err error) string {
	var outcome *service.InPlaceRestoreError
	if errors.As(err, &outcome) {
		return domain.ShownBackupID(outcome.Public)
	}
	return safeError(err)
}

// startRestoreJob files the restore and answers with its job; a restore that
// would duplicate or collide with a running one is refused.
func (h *BackupHandler) startRestoreJob(w http.ResponseWriter, r *http.Request, inst *domain.DatabaseInstance, req domain.RestoreRequest) {
	job, err := h.orchestrator.Start(r.Context(), inst, req)
	if err != nil {
		h.writeStartError(w, inst, err)
		return
	}
	writeJSON(w, h.scrubbedJob(job, inst.Namespace))
}

// writeStartError answers a restore job the orchestrator refused to start.
func (h *BackupHandler) writeStartError(w http.ResponseWriter, inst *domain.DatabaseInstance, err error) {
	var limit *service.OrgProjectLimitError
	switch {
	case errors.Is(err, storage.ErrRestoreAlreadyRunning):
		httpError(w, err.Error(), http.StatusConflict)
	case errors.As(err, &limit):
		h.writeRestoreCapacityError(w, inst, err)
	case errors.Is(err, service.ErrOrgCapacityNotConfigured):
		httpError(w, "restores are not available on this platform", http.StatusServiceUnavailable)
	default:
		httpError(w, safeError(err), http.StatusBadRequest)
	}
}

// GetRestoreJob polls a restore job by id, scoped to the project in the URL.
// 404 both when the job doesn't exist and when it belongs to another project
// — confirming existence would be the disclosure. The orchestrator updates
// the row as it progresses.
func (h *BackupHandler) GetRestoreJob(w http.ResponseWriter, r *http.Request) {
	if h.orchestrator == nil {
		httpError(w, "restore orchestrator not configured", http.StatusServiceUnavailable)
		return
	}
	projectID := chi.URLParam(r, "projectId")
	jobID := chi.URLParam(r, "jobId")
	job, err := h.orchestrator.Get(r.Context(), projectID, jobID)
	if err != nil {
		writePublicError(w, err, http.StatusInternalServerError)
		return
	}
	if job == nil {
		httpError(w, "restore job not found", http.StatusNotFound)
		return
	}
	namespace := ""
	if inst, instErr := h.svc.GetInstance(projectID); instErr == nil && inst != nil {
		namespace = inst.Namespace
	}
	writeJSON(w, h.scrubbedJob(job, namespace))
}

// scrubbedJob is the restore job as a customer reads it: the cluster's names are out of its failure text.
func (h *BackupHandler) scrubbedJob(job *domain.RestoreJob, namespace string) *domain.RestoreJob {
	if job == nil {
		return nil
	}
	scrubbed := *job
	scrubbed.FailureReason = domain.ShownBackupID(domain.ScrubClusterText(job.FailureReason, namespace))
	scrubbed.TargetValue = domain.ShownBackupID(job.TargetValue)
	return &scrubbed
}

// GetWalLag is a Docker-mode-only endpoint. K8s adapter doesn't
// implement WalLagAdvertiser so the dispatch returns 501.
func (h *BackupHandler) GetWalLag(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectId")
	info, err := h.svc.GetWalLag(r.Context(), projectID)
	if err != nil {
		if errors.Is(err, service.ErrWalLagUnsupported) {
			httpError(w, "wal-lag not implemented for this deployment mode", http.StatusNotImplemented)
			return
		}
		writePublicError(w, err, http.StatusInternalServerError)
		return
	}
	writeJSON(w, info)
}

// UpsertSchedule writes a backup_schedules row + replays it into
// the running cron. Body:
//
//	{ "cron": "0 2 * * *", "retentionDays": 7, "enabled": true }
//
// Self-hosted only: the hosted platform answers 409.
func (h *BackupHandler) UpsertSchedule(w http.ResponseWriter, r *http.Request) {
	if h.refuseHostedSchedule(w) {
		return
	}
	projectID := chi.URLParam(r, "projectId")
	var body struct {
		Cron          string `json:"cron"`
		RetentionDays *int   `json:"retentionDays"`
		Enabled       bool   `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httpError(w, "invalid request", http.StatusBadRequest)
		return
	}
	if body.Cron == "" {
		httpError(w, "cron is required", http.StatusBadRequest)
		return
	}
	if err := k8s.ValidateBackupSchedule(body.Cron); err != nil {
		httpError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if h.scheduler == nil {
		httpError(w, "scheduler not configured", http.StatusServiceUnavailable)
		return
	}
	retentionDays, ok := scheduleRetention(w, body.RetentionDays)
	if !ok {
		return
	}
	sch := &domain.BackupSchedule{
		ProjectID:     projectID,
		Cron:          body.Cron,
		RetentionDays: retentionDays,
		Enabled:       body.Enabled,
	}
	if err := h.scheduler.Register(r.Context(), sch); err != nil {
		log.Printf("backup schedule for %s: %v", projectID, err)
		httpError(w, "the backup schedule could not be saved; try again in a moment", http.StatusInternalServerError)
		return
	}
	writeJSON(w, sch)
}

// DeleteSchedule removes the persistent schedule + the live cron job.
func (h *BackupHandler) DeleteSchedule(w http.ResponseWriter, r *http.Request) {
	if h.refuseHostedSchedule(w) {
		return
	}
	projectID := chi.URLParam(r, "projectId")
	if h.scheduler == nil {
		httpError(w, "scheduler not configured", http.StatusServiceUnavailable)
		return
	}
	if err := h.scheduler.Unregister(r.Context(), projectID); err != nil {
		writePublicError(w, err, http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// backupInstant is the time shown for a backup: when it finished, else when it started.
func backupInstant(ref service.BackupRef) string {
	if ref.FinishedAt != "" {
		return ref.FinishedAt
	}
	return ref.StartedAt
}

// SetCreateBudget limits how often projects and databases are created.
func (h *BackupHandler) SetCreateBudget(budget *CreateBudget) { h.creates = budget }
