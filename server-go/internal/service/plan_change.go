package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/logsafe"
	"github.com/excalibase/provisioning-poc/internal/metrics"
)

var (
	// ErrRestartNotAccepted refuses a plan change that restarts a database with
	// one copy until the caller agrees or names a time (EXC-1086).
	ErrRestartNotAccepted = errors.New("this database has one copy, so changing its size restarts it and it is usually unavailable for less than a minute; send acceptRestart to go ahead now, or at with a later time")
	// ErrPlanChangeTime refuses a time that is not ahead, or too far ahead.
	ErrPlanChangeTime = errors.New("choose a time in the future, at most 30 days ahead")
	// errPlanChangeGone ends a planned change that was cancelled or replaced.
	errPlanChangeGone = errors.New("the planned change was cancelled or replaced")
)

const (
	planChangeHorizon = 30 * 24 * time.Hour
	// planChangeWindow is how long after its time a planned change is still
	// tried. Later than that it is given up, so a database never restarts long
	// after the time its owner picked.
	planChangeWindow = time.Hour
)

// ScheduledPlanChange is the move planned for later, as the owner sees it.
type ScheduledPlanChange struct {
	Tier domain.TierType `json:"tier"`
	At   time.Time       `json:"at"`
	// Missed is true when the change could not be made at its time.
	Missed bool `json:"missed"`
}

// TierOption adjusts a plan change.
type TierOption func(*tierChoices)

type tierChoices struct {
	acceptRestart bool
	planned       *k8s.PlanChange
}

// AcceptRestart records the caller's yes to the restart of a one-copy database.
func AcceptRestart(choices *tierChoices) { choices.acceptRestart = true }

// stillPlanned runs a planned change only while it is still the one noted; the
// yes to the restart was given by picking the time.
func stillPlanned(change k8s.PlanChange) TierOption {
	return func(choices *tierChoices) { choices.acceptRestart, choices.planned = true, &change }
}

func newTierChoices(options []TierOption) tierChoices {
	var choices tierChoices
	for _, option := range options {
		option(&choices)
	}
	return choices
}

// requireStillPlanned is checked under the project's lease, so a cancel or a
// new time that got there first wins.
func (s *ProvisioningService) requireStillPlanned(ctx context.Context, inst *domain.DatabaseInstance, planned *k8s.PlanChange) error {
	if planned == nil {
		return nil
	}
	cluster, err := s.projectCluster(ctx, inst)
	if err != nil {
		return err
	}
	noted, ok := k8s.ReadPlanChange(cluster)
	if !ok || noted.Missed || noted.ProjectID != planned.ProjectID || noted.Tier != planned.Tier || !noted.At.Equal(planned.At) {
		return errPlanChangeGone
	}
	return nil
}

// ScheduleTierChange notes a move onto the organization's plan to be made at
// at. A plan that would be refused now is refused now.
func (s *ProvisioningService) ScheduleTierChange(ctx context.Context, projectID string, tier domain.TierType, at time.Time) error {
	if err := s.orgGuard.CheckProject(ctx, projectID); err != nil {
		return err
	}
	if now := time.Now(); !at.After(now) || at.After(now.Add(planChangeHorizon)) {
		return ErrPlanChangeTime
	}
	inst, release, err := s.holdProject(ctx, projectID, OperationTierChange, requireActive)
	if err != nil {
		return err
	}
	defer release()
	orgTier, plan, err := s.tierChangePlan(ctx, inst, tier)
	if err != nil {
		return err
	}
	if inst.DBType == domain.MySQL {
		return ErrNotForMySQL
	}
	change, err := s.checkTierChange(ctx, inst, orgTier, plan)
	if err != nil {
		return err
	}
	noted := k8s.WithPlanChange(change.cluster, &k8s.PlanChange{ProjectID: projectID, Tier: string(orgTier), At: at.UTC()})
	if err := s.k8sClient.UpdateCRD(ctx, k8s.CNPGClusterGVR, inst.Namespace, noted); err != nil {
		return fmt.Errorf("note the planned plan change: %w", err)
	}
	return nil
}

// CancelScheduledTierChange drops the planned change. It takes the project's
// lease, so it is refused while the change is being made.
func (s *ProvisioningService) CancelScheduledTierChange(ctx context.Context, projectID string) error {
	if err := s.orgGuard.CheckProject(ctx, projectID); err != nil {
		return err
	}
	anyStatus := func(string, string) error { return nil }
	inst, release, err := s.holdProject(ctx, projectID, OperationTierChange, anyStatus)
	if err != nil {
		return err
	}
	defer release()
	if err := s.requireKubernetes(inst); err != nil {
		return err
	}
	if err := requirePostgres(inst); err != nil {
		return err
	}
	cluster, err := s.projectCluster(ctx, inst)
	if err != nil {
		return err
	}
	if _, ok := k8s.ReadPlanChange(cluster); !ok {
		return nil
	}
	if err := s.k8sClient.UpdateCRD(ctx, k8s.CNPGClusterGVR, inst.Namespace, k8s.WithPlanChange(cluster, nil)); err != nil {
		return fmt.Errorf("cancel the planned plan change: %w", err)
	}
	return nil
}

func scheduledPlanChange(cluster *unstructured.Unstructured) *ScheduledPlanChange {
	noted, ok := k8s.ReadPlanChange(cluster)
	if !ok {
		return nil
	}
	return &ScheduledPlanChange{Tier: domain.TierType(noted.Tier), At: noted.At, Missed: noted.Missed}
}

// planChangeRestarts reports whether moving onto orgTier now would restart the
// database. A plan it would be refused is reported as no restart: the refusal
// is what the caller then gets.
func (s *ProvisioningService) planChangeRestarts(ctx context.Context, inst *domain.DatabaseInstance,
	orgTier domain.TierType, cluster *unstructured.Unstructured) bool {
	if inst.Tier == orgTier {
		return false
	}
	_, plan, err := s.tierChangePlan(ctx, inst, orgTier)
	if err != nil {
		return false
	}
	size, err := k8s.ClusterStorageSize(cluster)
	if err != nil {
		return false
	}
	return k8s.PlanChangeRestarts(cluster, s.retieredCluster(ctx, cluster, plan, size.String()))
}

// RunDuePlanChanges makes every planned change whose time has come. One that
// fails is tried again on later passes until its window ends. Provisioning may
// read clusters in a project's namespace and nowhere else, so each namespace is
// listed on its own (EXC-1148); one that cannot be read is logged and the rest
// still run.
func (s *ProvisioningService) RunDuePlanChanges(ctx context.Context, now time.Time) {
	namespaces, err := ProjectNamespaces(s.store)(ctx)
	if err != nil {
		log.Printf("ERROR: planned plan changes: list project namespaces: %v", err)
		return
	}
	for _, namespace := range namespaces {
		clusters, err := s.k8sClient.ListCRDs(ctx, k8s.CNPGClusterGVR, namespace)
		if err != nil {
			log.Printf("ERROR: planned plan changes: list databases in %s: %v", logsafe.Value(namespace), err)
			continue
		}
		s.runDuePlanChangesIn(ctx, clusters, now)
	}
}

func (s *ProvisioningService) runDuePlanChangesIn(ctx context.Context, clusters []*unstructured.Unstructured, now time.Time) {
	for _, cluster := range clusters {
		noted, ok := k8s.ReadPlanChange(cluster)
		if !ok || noted.Missed || now.Before(noted.At) {
			continue
		}
		if !now.Before(noted.At.Add(planChangeWindow)) {
			s.markPlanChangeMissed(ctx, cluster, *noted)
			continue
		}
		err := s.ApplyOrgTier(ctx, noted.ProjectID, domain.TierType(noted.Tier), stillPlanned(*noted))
		if err != nil && !errors.Is(err, errPlanChangeGone) {
			log.Printf("WARN: planned plan change of %s not made yet: %v", noted.ProjectID, err)
		}
	}
}

// markPlanChangeMissed keeps the note so the owner is told. A write that loses
// to another writer is tried again on the next pass.
func (s *ProvisioningService) markPlanChangeMissed(ctx context.Context, cluster *unstructured.Unstructured, noted k8s.PlanChange) {
	noted.Missed = true
	if err := s.k8sClient.UpdateCRD(ctx, k8s.CNPGClusterGVR, cluster.GetNamespace(), k8s.WithPlanChange(cluster, &noted)); err != nil {
		log.Printf("ERROR: planned plan change of %s: record that it was not made: %v", noted.ProjectID, err)
		return
	}
	log.Printf("ERROR: planned plan change of %s was not made at its time and is given up", noted.ProjectID)
	countFailedOperation(metrics.OperationPlanChange, noted.ProjectID, nil)
}

// StartPlanChanges runs the planned changes every interval while this replica leads.
func (s *ProvisioningService) StartPlanChanges(ctx context.Context, leader LeaderChecker, every time.Duration) func() {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if isLeader(ctx, leader) {
					s.RunDuePlanChanges(ctx, time.Now())
				}
			}
		}
	}()
	return cancel
}
