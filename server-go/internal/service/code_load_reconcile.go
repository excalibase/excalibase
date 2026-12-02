package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/abuse"
	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// reconcileSurface names where a sighting came from, apart from a deploy request.
const reconcileSurface = "reconcile"

// CodeLoadStopper stops an app on the platform's say-so.
type CodeLoadStopper interface {
	StopApp(ctx context.Context, projectID, appID string) (*apphost.App, error)
}

// CodeLoadReconciler stops running apps whose stored environment, args or
// pre-deploy command now fail the code-load guard (EXC-844). The guard refuses
// at deploy time, so an app that was deployed before it, or by a path it did
// not see, keeps running until this finds it.
type CodeLoadReconciler struct {
	apps    CrashGuardApps
	stopper CodeLoadStopper
	sink    abuse.CodeLoadSink
	audit   abuse.AuditWriter
}

// NewCodeLoadReconciler: a nil sink or audit only records less; the stop still happens.
func NewCodeLoadReconciler(apps CrashGuardApps, stopper CodeLoadStopper, sink abuse.CodeLoadSink, audit abuse.AuditWriter) *CodeLoadReconciler {
	return &CodeLoadReconciler{apps: apps, stopper: stopper, sink: sink, audit: audit}
}

// Reconcile stops every running or failed app that fails the guard and returns
// how many it stopped. A stop that fails is returned (joined) and the rest still run.
func (r *CodeLoadReconciler) Reconcile(ctx context.Context) (int, error) {
	apps, err := r.apps.ListSuspendable()
	if err != nil {
		return 0, fmt.Errorf("list apps to reconcile: %w", err)
	}
	var failures []error
	stopped := 0
	for _, app := range apps {
		if ctx.Err() != nil {
			return stopped, errors.Join(append(failures, ctx.Err())...)
		}
		if app.Status != apphost.StatusRunning && app.Status != apphost.StatusFailed {
			continue
		}
		subject := appSubject(app, app.Image, app.Env, "system:code-load-reconcile", reconcileSurface)
		variables := abuse.CodeLoadVariablesOf(subject)
		if len(variables) == 0 {
			continue
		}
		if _, err := r.stopper.StopApp(ctx, app.ProjectID, app.ID); err != nil {
			failures = append(failures, fmt.Errorf("stop app %s/%s: %w", app.ProjectID, app.ID, err))
			continue
		}
		stopped++
		log.Printf("code-load reconcile: stopped app %s/%s, it loads code through %s", app.ProjectID, app.ID, strings.Join(variables, ","))
		r.record(ctx, subject, variables)
	}
	return stopped, errors.Join(failures...)
}

func (r *CodeLoadReconciler) record(ctx context.Context, subject abuse.AppSubject, variables []string) {
	if r.sink != nil {
		r.sink.CodeLoadSeen(ctx, abuse.CodeLoadSighting{Subject: subject, Variables: variables})
	}
	if r.audit == nil {
		return
	}
	now := time.Now().UTC()
	entry := &domain.AuditEntry{
		UserID: subject.Actor, Action: abuse.AuditActionEnvCodeStopped, Resource: "app", ResourceID: subject.AppID,
		ProjectID: subject.ProjectID, Timestamp: &now,
		Details: fmt.Sprintf("name=%q image=%q variables=%s", subject.Name, subject.Image, strings.Join(variables, ",")),
	}
	if err := r.audit.LogAudit(ctx, entry); err != nil {
		log.Printf("ERROR: audit of a stopped app in project %s: %v", subject.ProjectID, err)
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
