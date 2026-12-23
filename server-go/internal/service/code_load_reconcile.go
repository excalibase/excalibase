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
	stopFailedAuditEvery  = time.Hour
	breakerMetric         = "codeLoadReconcileBreaker"
	alertSeverityCritical = "CRITICAL"
	alertSeverityWarning  = "WARNING"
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

// CodeLoadNotifier tells the app's owners it was stopped. Optional.
type CodeLoadNotifier interface {
	AppStoppedForCode(ctx context.Context, app *apphost.App, variables []string)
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
	notify CodeLoadNotifier
	now    func() time.Time

	mu         sync.Mutex
	failedSeen map[string]time.Time
}

// WithNotifier sets who tells the owners an app was stopped.
func (r *CodeLoadReconciler) WithNotifier(notify CodeLoadNotifier) *CodeLoadReconciler {
	r.notify = notify
	return r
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

// flaggedApp is an app found loading outside code, with what it loads it through.
type flaggedApp struct {
	app       *apphost.App
	variables []string
}

// Reconcile finds the running or failed apps that fail the guard and stops them,
// unless more than MaxCodeLoadStopsPerRun are flagged: then it stops none, leaves
// every one as a review row and raises a platform alert, and stays that way until
// a run finds the cap or fewer. A mass match is a wrong matcher more often than an
// attack, so it is for a person to decide. Returns how many it stopped; a failure
// is returned (joined) and the rest still run.
func (r *CodeLoadReconciler) Reconcile(ctx context.Context) (int, error) {
	apps, err := r.apps.ListSuspendable()
	if err != nil {
		return 0, fmt.Errorf("list apps to reconcile: %w", err)
	}
	flagged, failures := r.findFlagged(ctx, apps)
	tripped := len(flagged) > MaxCodeLoadStopsPerRun
	r.trackBreaker(tripped, len(flagged))
	r.forgetUnflagged(flagged)
	if tripped {
		for _, item := range flagged {
			metrics.CodeLoadReconciled("held_back")
			r.recordHourly(ctx, item.app, item.variables, abuse.AuditActionEnvCodeHeldBack)
		}
		failures = append(failures, fmt.Errorf("%w: %d apps flagged, none stopped", ErrCodeLoadBreakerTripped, len(flagged)))
		return 0, errors.Join(failures...)
	}
	stopped := 0
	for _, item := range flagged {
		if ctx.Err() != nil {
			return stopped, errors.Join(append(failures, ctx.Err())...)
		}
		did, err := r.stop(ctx, item)
		if err != nil {
			failures = append(failures, err)
		}
		if did {
			stopped++
		}
	}
	return stopped, errors.Join(failures...)
}

func (r *CodeLoadReconciler) findFlagged(ctx context.Context, apps []*apphost.App) ([]flaggedApp, []error) {
	var flagged []flaggedApp
	var failures []error
	for _, app := range apps {
		if ctx.Err() != nil {
			return flagged, append(failures, ctx.Err())
		}
		if app.Status != apphost.StatusRunning && app.Status != apphost.StatusFailed {
			continue
		}
		variables, err := r.target.CodeLoadVariables(app)
		if len(variables) > 0 {
			flagged = append(flagged, flaggedApp{app: app, variables: variables})
		} else if err != nil {
			failures = append(failures, fmt.Errorf("read app %s/%s: %w", app.ProjectID, app.ID, err))
		}
	}
	return flagged, failures
}

// trackBreaker raises the platform alert while a run holds apps back and resolves it when one does not.
func (r *CodeLoadReconciler) trackBreaker(tripped bool, flagged int) {
	if r.alerts == nil {
		return
	}
	r.alerts.Track("", breakerMetric, tripped, func() domain.Alert {
		return domain.Alert{
			ID:       fmt.Sprintf("%s-%d", breakerMetric, r.now().UnixNano()),
			Severity: alertSeverityCritical,
			Message:  fmt.Sprintf("%d apps load code from outside their image. More than %d at once is held for a person: none were stopped. Review them in the behaviour review list.", flagged, MaxCodeLoadStopsPerRun),
		}
	})
}

func (r *CodeLoadReconciler) stop(ctx context.Context, item flaggedApp) (bool, error) {
	app := item.app
	stoppedVariables, did, err := r.target.StopAppLoadingCode(ctx, app.ProjectID, app.ID)
	switch {
	case err != nil:
		metrics.CodeLoadReconciled("stop_failed")
		r.recordHourly(ctx, app, item.variables, abuse.AuditActionEnvCodeStopFailed)
		return false, fmt.Errorf("stop app %s/%s: %w", app.ProjectID, app.ID, err)
	case !did:
		return false, nil
	}
	metrics.CodeLoadReconciled("stopped")
	log.Printf("code-load reconcile: stopped app %s/%s, it loads code through %s", app.ProjectID, app.ID, strings.Join(stoppedVariables, ","))
	r.record(ctx, r.subject(app), stoppedVariables, abuse.AuditActionEnvCodeStopped)
	if r.notify != nil {
		r.notify.AppStoppedForCode(ctx, app, stoppedVariables)
	}
	return true, nil
}

func (r *CodeLoadReconciler) subject(app *apphost.App) abuse.AppSubject {
	return appSubject(app, app.Image, app.Env, "system:code-load-reconcile", reconcileSurface)
}

// recordHourly writes a review and audit row for an app left running, at most once an hour per app and action.
func (r *CodeLoadReconciler) recordHourly(ctx context.Context, app *apphost.App, variables []string, action string) {
	if r.dueForRecord(action + "/" + app.ID) {
		r.record(ctx, r.subject(app), variables, action)
	}
}

// forgetUnflagged drops the hourly limits of apps that are no longer flagged.
func (r *CodeLoadReconciler) forgetUnflagged(flagged []flaggedApp) {
	still := make(map[string]bool, len(flagged))
	for _, item := range flagged {
		still[item.app.ID] = true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for key := range r.failedSeen {
		if !still[key[strings.Index(key, "/")+1:]] {
			delete(r.failedSeen, key)
		}
	}
}

// dueForRecord is true at most once an hour per key, so a stop that fails every minute is one row an hour.
func (r *CodeLoadReconciler) dueForRecord(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	if last, ok := r.failedSeen[key]; ok && now.Sub(last) < stopFailedAuditEvery {
		return false
	}
	r.failedSeen[key] = now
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
