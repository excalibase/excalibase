package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// CopiesReconcilerConfig wires the reconciler.
type CopiesReconcilerConfig struct {
	Instances storage.InstanceStore
	Kube      k8s.KubeClient
	// CopiesOn reports whether a database's copies are its own choice (the same
	// answer the service gives): only then is a replication rule raised, and a
	// row that disagrees with its cluster is reported, not overwritten.
	CopiesOn func(ctx context.Context) bool
	// Claimer is the lease user operations hold; a project it refuses is skipped this pass.
	Claimer ProjectOperationClaimer
	// LateSessions ends the old sessions of copies a password reset found not ready (bug 58); nil does nothing.
	LateSessions LateSessionEnder
	// LateEvery is how often they are looked for; it defaults to DefaultLateSessionsEvery.
	LateEvery time.Duration
	// Filling tends the MySQL databases whose new copies are filling, as often as the above; nil does nothing.
	Filling CopiesTender
}

// DefaultLateSessionsEvery is how soon after a copy is ready its old sessions end: the work is one cheap
// read of the pending rows, so it runs far more often than the copies pass.
const DefaultLateSessionsEvery = 20 * time.Second

// LateSessionEnder is the service side of ending a late copy's old sessions.
type LateSessionEnder interface {
	ProjectsWithLateSessions(ctx context.Context) ([]string, error)
	EndLateSessions(ctx context.Context, inst *domain.DatabaseInstance) error
}

// CopiesTender is the service side of a MySQL database whose copies are filling.
type CopiesTender interface {
	ProjectsFillingCopies(ctx context.Context) ([]string, error)
	TendCopiesFilling(ctx context.Context, inst *domain.DatabaseInstance) error
}

// CopiesReconciler keeps what a database records about its copies true to its
// cluster (EXC-952): it raises a three-copy Postgres database from preferred to
// required replication once every copy is ready, and it fills or repairs the
// recorded copies. It never lowers a rule.
type CopiesReconciler struct {
	cfg CopiesReconcilerConfig
	// fillingFailures is what the last tick said of each project, so a failure
	// that goes on is logged once. Only the reconcile goroutine uses it.
	fillingFailures map[string]string
}

// CopiesReport is what one pass did.
type CopiesReport struct {
	// Raised counts databases whose rule went from preferred to required.
	Raised int
	// Repaired counts rows that disagreed with their cluster and were corrected
	// while per-database copies are off.
	Repaired int
	// Drift lists the rows that disagree with their cluster while copies are on:
	// reported, never overwritten, because the row may be the owner's choice.
	Drift  []string
	Failed []error
}

func NewCopiesReconciler(cfg CopiesReconcilerConfig) *CopiesReconciler {
	return &CopiesReconciler{cfg: cfg}
}

// ReconcileOnce visits every running Kubernetes database.
func (r *CopiesReconciler) ReconcileOnce(ctx context.Context) CopiesReport {
	var report CopiesReport
	instances, err := r.cfg.Instances.FindAll()
	if err != nil {
		report.Failed = append(report.Failed, fmt.Errorf(listProjectsFailed, err))
		return report
	}
	for _, inst := range instances {
		if !runsOwnCluster(inst) {
			continue
		}
		if err := r.reconcileClaimed(ctx, inst, &report); err != nil {
			report.Failed = append(report.Failed, fmt.Errorf(errProjectFmt, inst.ProjectID, err))
		}
	}
	return report
}

// reconcileClaimed visits one project while holding its lease, so a resize or a
// copies change under way is not raced; a busy project waits for the next pass.
func (r *CopiesReconciler) reconcileClaimed(ctx context.Context, inst *domain.DatabaseInstance, report *CopiesReport) error {
	release, claimed, err := r.cfg.Claimer.Claim(ctx, inst.ProjectID, OperationCopiesReconcile)
	if err != nil {
		return fmt.Errorf("claim the project: %w", err)
	}
	if !claimed {
		return nil
	}
	defer release()
	return r.reconcile(ctx, inst, report)
}

// runsOwnCluster is a running Kubernetes database: paused ones are hibernated
// and left as they are.
func runsOwnCluster(inst *domain.DatabaseInstance) bool {
	return inst.DeploymentMode != domain.ModeDocker && !inst.NoDatabase && inst.Status == string(domain.StatusActive)
}

func (r *CopiesReconciler) reconcile(ctx context.Context, inst *domain.DatabaseInstance, report *CopiesReport) error {
	gvr, name, field := copiesCluster(inst)
	cluster, err := r.cfg.Kube.GetCRD(ctx, gvr, inst.Namespace, name)
	if err != nil {
		return fmt.Errorf(errGetCRDFmt, err)
	}
	running, _, _ := unstructured.NestedInt64(cluster.Object, "spec", field)
	copiesOn := r.cfg.CopiesOn(ctx)
	r.recordCopies(inst, int(max(running, 1)), copiesOn, report)
	if inst.DBType == domain.MySQL {
		// A plan move left settings behind that nothing names (EXC-1244).
		return k8s.RemoveUnusedMySQLSettings(ctx, r.cfg.Kube, cluster)
	}
	if inst.DBType != domain.PostgreSQL || !copiesOn {
		return nil
	}
	raised, changed := k8s.RaiseSynchronousRule(cluster)
	if !changed {
		return nil
	}
	if err := r.cfg.Kube.UpdateCRD(ctx, gvr, inst.Namespace, raised); err != nil {
		return fmt.Errorf("raise the replication rule: %w", err)
	}
	report.Raised++
	return nil
}

// recordCopies fills an unrecorded row and handles one that disagrees with its cluster.
func (r *CopiesReconciler) recordCopies(inst *domain.DatabaseInstance, running int, copiesOn bool, report *CopiesReport) {
	recorder, ok := r.cfg.Instances.(storage.ProjectCopiesStore)
	if !ok {
		return
	}
	if inst.Copies == nil {
		if _, err := recorder.FillCopiesIfUnset(inst.ProjectID, running); err != nil {
			report.Failed = append(report.Failed, fmt.Errorf("project %s: fill copies: %w", inst.ProjectID, err))
		}
		return
	}
	if *inst.Copies == running {
		return
	}
	if copiesOn {
		report.Drift = append(report.Drift, fmt.Sprintf("%s records %d copies and runs %d", inst.ProjectID, *inst.Copies, running))
		return
	}
	if err := recorder.UpdateCopiesIfStatus(inst.ProjectID, running, inst.Status); err != nil {
		report.Failed = append(report.Failed, fmt.Errorf("project %s: repair copies: %w", inst.ProjectID, err))
		return
	}
	report.Repaired++
}

// Start reconciles at once and then every interval while this replica leads.
func (r *CopiesReconciler) Start(ctx context.Context, leader LeaderChecker, every time.Duration) func() {
	ctx, cancel := context.WithCancel(ctx)
	lateEvery := r.cfg.LateEvery
	if lateEvery <= 0 {
		lateEvery = DefaultLateSessionsEvery
	}
	go func() {
		r.reconcileIfLeader(ctx, leader)
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		lateTicker := time.NewTicker(lateEvery)
		defer lateTicker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				r.reconcileIfLeader(ctx, leader)
			case <-lateTicker.C:
				r.endLateIfLeader(ctx, leader)
				r.tendFillingIfLeader(ctx, leader)
			}
		}
	}()
	return cancel
}

func (r *CopiesReconciler) reconcileIfLeader(ctx context.Context, leader LeaderChecker) {
	ok, err := leader.IsLeader(ctx)
	if err != nil {
		log.Printf("ERROR: copies reconcile: leadership check: %v", err)
		return
	}
	if !ok {
		return
	}
	report := r.ReconcileOnce(ctx)
	for _, err := range report.Failed {
		log.Printf("ERROR: copies reconcile: %v", err)
	}
	for _, drift := range report.Drift {
		log.Printf("WARN: copies reconcile: %s", drift)
	}
	if report.Raised > 0 || report.Repaired > 0 {
		log.Printf("INFO: copies reconcile: %d replication rules raised, %d rows repaired", report.Raised, report.Repaired)
	}
}

// OperationCopiesReconcile holds the project lease while the copies reconcile visits it.
const OperationCopiesReconcile ProjectOperation = "copies reconcile"

const errProjectFmt = "project %s: %w"

func (r *CopiesReconciler) endLateIfLeader(ctx context.Context, leader LeaderChecker) {
	ok, err := leader.IsLeader(ctx)
	if err != nil {
		log.Printf("ERROR: late sessions: leadership check: %v", err)
		return
	}
	if !ok {
		return
	}
	for _, err := range r.EndLateOnce(ctx).Failed {
		log.Printf("ERROR: late sessions: %v", err)
	}
}

// EndLateOnce ends the old sessions of every project that has a copy waiting. A project that is not running is
// left as it is; one whose lease is held (a reset under way) waits for the next pass.
func (r *CopiesReconciler) EndLateOnce(ctx context.Context) CopiesReport {
	var report CopiesReport
	if r.cfg.LateSessions == nil {
		return report
	}
	projects, err := r.cfg.LateSessions.ProjectsWithLateSessions(ctx)
	if err != nil {
		report.Failed = append(report.Failed, fmt.Errorf("list copies waiting: %w", err))
		return report
	}
	for _, projectID := range projects {
		if err := r.endLateClaimed(ctx, projectID); err != nil {
			report.Failed = append(report.Failed, fmt.Errorf(errProjectFmt, projectID, err))
		}
	}
	return report
}

func (r *CopiesReconciler) endLateClaimed(ctx context.Context, projectID string) error {
	return r.visitClaimed(ctx, projectID, "end sessions on", r.cfg.LateSessions.EndLateSessions)
}

// visitClaimed runs visit on a running project while holding its lease.
func (r *CopiesReconciler) visitClaimed(ctx context.Context, projectID, purpose string,
	visit func(context.Context, *domain.DatabaseInstance) error) error {
	release, claimed, err := r.cfg.Claimer.Claim(ctx, projectID, OperationCopiesReconcile)
	if err != nil {
		return fmt.Errorf("claim the project: %w", err)
	}
	if !claimed {
		return nil
	}
	defer release()
	// Read under the lease: a project paused, deleted or changed since the list is judged as it is now.
	inst, err := r.cfg.Instances.FindByProjectID(projectID)
	if errors.Is(err, storage.ErrProjectNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("find the project to %s: %w", purpose, err)
	}
	if inst == nil || !runsOwnCluster(inst) {
		return nil
	}
	return visit(ctx, inst)
}

func (r *CopiesReconciler) tendFillingIfLeader(ctx context.Context, leader LeaderChecker) {
	if r.cfg.Filling == nil {
		return
	}
	ok, err := leader.IsLeader(ctx)
	if err != nil {
		log.Printf("ERROR: filling copies: leadership check: %v", err)
		return
	}
	if !ok {
		return
	}
	failures := map[string]string{}
	projects, err := r.cfg.Filling.ProjectsFillingCopies(ctx)
	if err != nil {
		failures[""] = err.Error()
	}
	for _, projectID := range projects {
		if err := r.visitClaimed(ctx, projectID, "tend the copies of", r.cfg.Filling.TendCopiesFilling); err != nil {
			failures[projectID] = fmt.Errorf(errProjectFmt, projectID, err).Error()
		}
	}
	for key, failure := range failures {
		if r.fillingFailures[key] != failure {
			log.Printf("ERROR: filling copies: %s", failure)
		}
	}
	r.fillingFailures = failures
}
