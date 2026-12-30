package service

import (
	"context"
	"fmt"
	"time"

	"github.com/robfig/cron/v3"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// BackupStanding is whether a database has the finished backup it should have (EXC-1335).
type BackupStanding string

const (
	// BackupStandingUnknown says neither: none is owed yet, one is running, or the database is not running.
	BackupStandingUnknown BackupStanding = ""
	BackupCurrent         BackupStanding = "current"
	BackupOverdue         BackupStanding = "overdue"
	// BackupNotOwed is a schedule of a single host that was switched off.
	BackupNotOwed BackupStanding = "not-owed"
)

const (
	backupOwedAfter = 24 * time.Hour
	// backupRunMargin is the time a run has to finish after the day or its due time has passed.
	backupRunMargin = time.Hour
)

// ClusterRunsSince is since when a database's cluster serves, and whether it sleeps.
type ClusterRunsSince func(ctx context.Context, inst *domain.DatabaseInstance) (since time.Time, asleep bool, err error)

// ScheduleOf is a project's own schedule in the platform's table, nil when it has none there.
type ScheduleOf func(ctx context.Context, projectID string) (*domain.BackupSchedule, error)

// SetStandingSources gives Standing the cluster, the schedule table and the clock. Each may be nil.
func (s *BackupService) SetStandingSources(runs ClusterRunsSince, schedules ScheduleOf, now func() time.Time) {
	s.runsSince, s.scheduleOf, s.standingNow = runs, schedules, now
}

// owesBackups is a running database that is meant to be backed up.
func owesBackups(inst *domain.DatabaseInstance) bool {
	return inst.Status == string(domain.StatusActive) && !inst.NoDatabase && backupsOn(inst)
}

// Standing reads the project's backups. A list, schedule or cluster that cannot be read is an error,
// never an overdue or a current.
func (s *BackupService) Standing(ctx context.Context, inst *domain.DatabaseInstance) (BackupStanding, error) {
	if !owesBackups(inst) {
		return BackupStandingUnknown, nil
	}
	adapter, err := s.adapterFor(inst)
	if err != nil {
		return BackupStandingUnknown, err
	}
	refs, err := adapter.List(ctx, inst)
	if err != nil {
		return BackupStandingUnknown, fmt.Errorf(listBackupsFailed, inst.ProjectID, err)
	}
	schedule, off, err := s.scheduleFor(ctx, inst)
	if err != nil {
		return BackupStandingUnknown, err
	}
	if off {
		return BackupNotOwed, nil
	}
	now := time.Now()
	if s.standingNow != nil {
		now = s.standingNow()
	}
	if newest, ok := newestCompletedBackup(refs); ok && !backupDue(schedule, backupInstant(newest), now) {
		return BackupCurrent, nil
	}
	if runningBackup(refs, now) || !backupDue(schedule, runningSince(inst), now) {
		return BackupStandingUnknown, nil
	}
	return s.standingOfCluster(ctx, inst, schedule, now)
}

// standingOfCluster is the last word on a database whose backups look overdue: one asleep, just woken
// or just added to an older project owes nothing yet.
func (s *BackupService) standingOfCluster(ctx context.Context, inst *domain.DatabaseInstance, schedule string, now time.Time) (BackupStanding, error) {
	if s.runsSince == nil {
		return BackupOverdue, nil
	}
	since, asleep, err := s.runsSince(ctx, inst)
	if err != nil {
		return BackupStandingUnknown, err
	}
	if asleep || !backupDue(schedule, since, now) {
		return BackupStandingUnknown, nil
	}
	return BackupOverdue, nil
}

// scheduleFor is the schedule the database's backups run on. off is one switched off by hand, which only a
// single host allows; one that is missing may be a fault, so the project's own still counts.
func (s *BackupService) scheduleFor(ctx context.Context, inst *domain.DatabaseInstance) (schedule string, off bool, err error) {
	if s.scheduleOf == nil {
		return inst.BackupSchedule, false, nil
	}
	own, err := s.scheduleOf(ctx, inst.ProjectID)
	if err != nil {
		return "", false, fmt.Errorf("read the backup schedule of %s: %w", inst.ProjectID, err)
	}
	if own != nil && own.Enabled {
		return own.Cron, false, nil
	}
	return inst.BackupSchedule, own != nil && platformScheduled(inst), nil
}

// backupDue is true when from lies more than a day back and, for a schedule that runs less often,
// its first run after from has had its time. A zero from is long ago.
func backupDue(schedule string, from, now time.Time) bool {
	if from.IsZero() {
		return true
	}
	due := from.Add(backupOwedAfter)
	if parsed, err := cron.ParseStandard(schedule); err == nil {
		if next := parsed.Next(from.UTC()); next.After(due) {
			due = next
		}
	}
	return now.After(due.Add(backupRunMargin))
}

// runningSince is the later of the database's creation and its last resume.
func runningSince(inst *domain.DatabaseInstance) time.Time {
	var since time.Time
	for _, at := range []*domain.FlexTime{inst.CreatedAt, inst.LastActiveAt} {
		if at != nil && at.After(since) {
			since = at.Time
		}
	}
	return since
}

// runningBackup is a backup in progress that started within the last day; one stuck longer excuses nothing.
func runningBackup(refs []BackupRef, now time.Time) bool {
	for _, ref := range refs {
		if ref.Status == backupStatusInProgress && now.Sub(backupInstant(ref)) < backupOwedAfter {
			return true
		}
	}
	return false
}

// ClusterRuns reads ClusterRunsSince from a CloudNativePG or MOCO cluster. A single host has no cluster.
func ClusterRuns(client k8s.KubeClient) ClusterRunsSince {
	return func(ctx context.Context, inst *domain.DatabaseInstance) (time.Time, bool, error) {
		if inst.DeploymentMode == domain.ModeDocker {
			return time.Time{}, false, nil
		}
		gvr, name, serving := k8s.CNPGClusterGVR, inst.Infra.PostgresCluster(), "Ready"
		if inst.DBType == domain.MySQL {
			gvr, name, serving = k8s.MOCOClusterGVR, k8s.MySQLClusterName(inst.Infra), "Available"
		}
		cluster, err := client.GetCRD(ctx, gvr, inst.Namespace, name)
		if err != nil {
			return time.Time{}, false, fmt.Errorf("get the cluster of %s: %w", inst.ProjectID, err)
		}
		return conditionSince(cluster, serving), gvr == k8s.CNPGClusterGVR && k8s.ClusterAsleep(cluster), nil
	}
}

// conditionSince is when a condition last turned true, zero when the cluster does not say.
func conditionSince(cluster *unstructured.Unstructured, kind string) time.Time {
	conditions, _, _ := unstructured.NestedSlice(cluster.Object, cnpgStatusField, "conditions")
	for _, entry := range conditions {
		condition, ok := entry.(map[string]interface{})
		if !ok || condition["type"] != kind || condition["status"] != "True" {
			continue
		}
		stamp, _ := condition["lastTransitionTime"].(string)
		if at, err := time.Parse(time.RFC3339, stamp); err == nil {
			return at
		}
	}
	return time.Time{}
}
