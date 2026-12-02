package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/abuse"
	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/metrics"
)

const (
	// MaxCodeLoadStopsPerRun is the circuit breaker: past it a run stops nothing more,
	// raises a platform alert and leaves the rest as review rows.
	MaxCodeLoadStopsPerRun = 5
	// stopFailedAuditEvery bounds the rows a stop that keeps failing writes, per app.
	stopFailedAuditEvery = time.Hour
	breakerMetric        = "codeLoadReconcileBreaker"
)

// ErrCodeLoadBreakerTripped: a run found more apps than it may stop on its own.
var ErrCodeLoadBreakerTripped = errors.New("code-load reconcile: too many apps to stop automatically")

// reconcileSurface names where a sighting came from, apart from a deploy request.
const reconcileSurface = "reconcile"

// CodeLoadTarget reads what an app loads and stops it. AppDeployService is one.
type CodeLoadTarget interface {
	// CodeLoadVariables covers the stored app and the config of its last succeeded deploy.
	CodeLoadVariables(app *apphost.App) ([]string, error)
	// StopAppLoadingCode re-checks under the app's lease; the bool is whether it stopped the app.
	StopAppLoadingCode(ctx context.Context, projectID, appID string) ([]string, bool, error)
}

// CodeLoadReconciler stops running apps whose stored environment, args or
// pre-deploy command, or those of their last deploy, fail the code-load guard
// (EXC-844). The guard refuses at deploy time, so an app deployed before it,
// or by a path it did not see, keeps running until this finds it.
type CodeLoadReconciler struct {
	apps   CrashGuardApps
	target CodeLoadTarget
	sink   abuse.CodeLoadSink
	audit  abuse.AuditWriter
	alerts CrashAlerter
	now    func() time.Time

	mu         sync.Mutex
	failedSeen map[string]time.Time
}

// WithAlerts sets where the circuit breaker raises its platform alert.
func (r *CodeLoadReconciler) WithAlerts(alerts CrashAlerter) *CodeLoadReconciler {
	r.alerts = alerts
	return r
}

// NewCodeLoadReconciler: a nil sink or audit only records less; the stop still happens.
func NewCodeLoadReconciler(apps CrashGuardApps, target CodeLoadTarget, sink abuse.CodeLoadSink, audit abuse.AuditWriter) *CodeLoadReconciler {
	return &CodeLoadReconciler{apps: apps, target: target, sink: sink, audit: audit, now: time.Now, failedSeen: map[string]time.Time{}}
}

// Reconcile stops every running or failed app that fails the guard, up to
// MaxCodeLoadStopsPerRun, and returns how many it stopped. A failure is returned
// (joined) and the rest still run. Past the cap it only writes review rows.
func (r *CodeLoadReconciler) Reconcile(ctx context.Context) (int, error) {
	apps, err := r.apps.ListSuspendable()
	if err != nil {
		return 0, fmt.Errorf("list apps to reconcile: %w", err)
	}
	var failures []error
	stopped, heldBack := 0, 0
	for _, app := range apps {
		if ctx.Err() != nil {
			return stopped, errors.Join(append(failures, ctx.Err())...)
		}
		if app.Status != apphost.StatusRunning && app.Status != apphost.StatusFailed {
			continue
		}
		did, held, err := r.reconcileApp(ctx, app, stopped >= MaxCodeLoadStopsPerRun)
		if err != nil {
			failures = append(failures, err)
		}
		if did {
			stopped++
		}
		if held {
			heldBack++
		}
	}
	if r.trackBreaker(heldBack) {
		failures = append(failures, fmt.Errorf("%w: %d stopped, %d left running for a person to review", ErrCodeLoadBreakerTripped, stopped, heldBack))
	}
	return stopped, errors.Join(failures...)
}

// trackBreaker raises the platform alert while a run holds apps back and resolves it when one does not.
func (r *CodeLoadReconciler) trackBreaker(heldBack int) bool {
	tripped := heldBack > 0
	if r.alerts != nil {
		r.alerts.Track("", breakerMetric, tripped, func() domain.Alert {
			return domain.Alert{
				ID:       fmt.Sprintf("%s-%d", breakerMetric, r.now().UnixNano()),
				Severity: "CRITICAL",
				Message:  fmt.Sprintf("%d apps load code from outside their image and were left running: the automatic stop is capped at %d a run. Review them in the behaviour review list.", heldBack, MaxCodeLoadStopsPerRun),
			}
		})
	}
	return tripped
}

// reconcileApp returns whether it stopped the app and whether the breaker held it back.
func (r *CodeLoadReconciler) reconcileApp(ctx context.Context, app *apphost.App, breakerOpen bool) (stopped, heldBack bool, err error) {
	variables, err := r.target.CodeLoadVariables(app)
	if len(variables) == 0 {
		if err != nil {
			return false, false, fmt.Errorf("read app %s/%s: %w", app.ProjectID, app.ID, err)
		}
		return false, false, nil
	}
	subject := appSubject(app, app.Image, app.Env, "system:code-load-reconcile", reconcileSurface)
	if breakerOpen {
		metrics.CodeLoadReconciled("held_back")
		r.record(ctx, subject, variables, abuse.AuditActionEnvCodeStopFailed)
		return false, true, nil
	}
	stoppedVariables, did, err := r.target.StopAppLoadingCode(ctx, app.ProjectID, app.ID)
	switch {
	case err != nil:
		metrics.CodeLoadReconciled("stop_failed")
		if r.dueForFailureRecord(app.ID) {
			r.record(ctx, subject, variables, abuse.AuditActionEnvCodeStopFailed)
		}
		return false, false, fmt.Errorf("stop app %s/%s: %w", app.ProjectID, app.ID, err)
	case !did:
		return false, false, nil
	}
	metrics.CodeLoadReconciled("stopped")
	log.Printf("code-load reconcile: stopped app %s/%s, it loads code through %s", app.ProjectID, app.ID, strings.Join(stoppedVariables, ","))
	r.record(ctx, subject, stoppedVariables, abuse.AuditActionEnvCodeStopped)
	return true, false, nil
}

// dueForFailureRecord is true at most once an hour per app, so a stop that fails every minute is one row an hour.
func (r *CodeLoadReconciler) dueForFailureRecord(appID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	if last, ok := r.failedSeen[appID]; ok && now.Sub(last) < stopFailedAuditEvery {
		return false
	}
	r.failedSeen[appID] = now
	return true
}

// record writes the review and the audit row for an app found loading code, stopped or not.
func (r *CodeLoadReconciler) record(ctx context.Context, subject abuse.AppSubject, variables []string, action string) {
	if r.sink != nil {
		r.sink.CodeLoadSeen(ctx, abuse.CodeLoadSighting{Subject: subject, Variables: variables})
	}
	if r.audit == nil {
		return
	}
	now := time.Now().UTC()
	entry := &domain.AuditEntry{
		UserID: subject.Actor, Action: action, Resource: "app", ResourceID: subject.AppID,
		ProjectID: subject.ProjectID, Timestamp: &now,
		Details: fmt.Sprintf("name=%q image=%q variables=%s", subject.Name, subject.Image, strings.Join(variables, ",")),
	}
	if err := r.audit.LogAudit(ctx, entry); err != nil {
		log.Printf("ERROR: audit of an app that loads code in project %s: %v", subject.ProjectID, err)
	}
}

// Start reconciles once at boot and then every interval, while this replica leads.
// Returns a function that stops it.
func (r *CodeLoadReconciler) Start(ctx context.Context, leader LeaderChecker, every time.Duration) func() {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		r.reconcileIfLeader(ctx, leader)
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				r.reconcileIfLeader(ctx, leader)
			}
		}
	}()
	return cancel
}

func (r *CodeLoadReconciler) reconcileIfLeader(ctx context.Context, leader LeaderChecker) {
	leading, err := leader.IsLeader(ctx)
	if err != nil {
		log.Printf("code-load reconcile: leadership check: %v", err)
		return
	}
	if !leading {
		return
	}
	if _, err := r.Reconcile(ctx); err != nil {
		log.Printf("ERROR: code-load reconcile: %v", err)
	}
}
