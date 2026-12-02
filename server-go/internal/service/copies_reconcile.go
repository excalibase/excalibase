package service

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// CopiesReconcilerConfig wires the reconciler.
type CopiesReconcilerConfig struct {
	Instances storage.InstanceStore
	Kube      k8s.KubeClient
	Flags     features.Flags
}

// CopiesReconciler keeps what a database records about its copies true to its
// cluster (EXC-952): it raises a three-copy Postgres database from preferred to
// required replication once every copy is ready, and it fills or repairs the
// recorded copies. It never lowers a rule.
type CopiesReconciler struct {
	cfg CopiesReconcilerConfig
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
		report.Failed = append(report.Failed, fmt.Errorf(errListProjects, err))
		return report
	}
	for _, inst := range instances {
		if !runsOwnCluster(inst) {
			continue
		}
		if err := r.reconcile(ctx, inst, &report); err != nil {
			report.Failed = append(report.Failed, fmt.Errorf(errProjectFmt, inst.ProjectID, err))
		}
	}
	return report
}

// runsOwnCluster is a running Kubernetes database: paused ones are hibernated
// and left as they are.
func runsOwnCluster(inst *domain.DatabaseInstance) bool {
	return inst.DeploymentMode != domain.ModeDocker && !inst.NoDatabase && inst.Status == string(domain.StatusActive)
}

func (r *CopiesReconciler) reconcile(ctx context.Context, inst *domain.DatabaseInstance, report *CopiesReport) error {
	gvr, name, field := k8s.CNPGClusterGVR, inst.ProjectID+postgresSuffix, cnpgInstancesField
	if inst.DBType == domain.MySQL {
		gvr, name, field = k8s.MOCOClusterGVR, k8s.MySQLClusterName(inst.ProjectID), mocoReplicasField
	}
	cluster, err := r.cfg.Kube.GetCRD(ctx, gvr, inst.Namespace, name)
	if err != nil {
		return fmt.Errorf(errGetCRDFmt, err)
	}
	running, _, _ := unstructured.NestedInt64(cluster.Object, "spec", field)
	r.recordCopies(inst, max(int(running), 1), report)
	if inst.DBType != domain.PostgreSQL {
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
func (r *CopiesReconciler) recordCopies(inst *domain.DatabaseInstance, running int, report *CopiesReport) {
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
	if features.Enabled(context.Background(), r.cfg.Flags, features.DBHA) {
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

const (
	errListProjects = "list projects: %w"
	errProjectFmt   = "project %s: %w"
)
