package service

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// ContainerParityEvery is how often the parity check runs.
const ContainerParityEvery = 5 * time.Minute

// ContainerParityMetric keys the one platform alert the check raises.
const ContainerParityMetric = "platform.container_sync_parity"

const containerParitySeverity = "CRITICAL"

// ContainerParityChecker reads the parity counts from the platform database.
type ContainerParityChecker interface {
	ContainerParity(ctx context.Context) (domain.ContainerParity, error)
}

// ContainerSweeper removes the containers the old binary's delete left marked
// DELETED once no app or site holds them.
type ContainerSweeper interface {
	SweepDeletedContainers(ctx context.Context) (int, error)
}

// RetainedBackupPurger removes the retained service backups of deleted containers once their retention has ended.
type RetainedBackupPurger interface {
	PurgeDue(ctx context.Context) (int, error)
	// Stuck counts the retained backups whose purge has failed over and over.
	Stuck(ctx context.Context) (int, error)
}

// RetainedBackupPurgeMetric keys the platform alert raised while retained service backups keep failing to purge.
const RetainedBackupPurgeMetric = "platform.retained_service_backup_purge"

// ContainerParityJob alerts when the mirror triggers of the previous binary
// and the projects table disagree, or a trigger recorded an error (EXC-764
// R1). One platform alert stays open while anything is off and resolves when
// the next check is clean.
type ContainerParityJob struct {
	checker  ContainerParityChecker
	alerts   *AlertingService
	leader   LeaderChecker
	notifier AlertNotifier
	sweeper  ContainerSweeper
	purger   RetainedBackupPurger
	older    RemovalGate
}

// NewContainerParityJob builds the job; a nil leader means this replica always leads.
func NewContainerParityJob(checker ContainerParityChecker, alerts *AlertingService, leader LeaderChecker) *ContainerParityJob {
	return &ContainerParityJob{checker: checker, alerts: alerts, leader: leader}
}

// SetNotifier sends every raised or resolved alert on; without one it is only recorded.
func (j *ContainerParityJob) SetNotifier(notifier AlertNotifier) { j.notifier = notifier }

// SetSweeper makes each leading run remove marked containers before it checks.
func (j *ContainerParityJob) SetSweeper(sweeper ContainerSweeper) { j.sweeper = sweeper }

// SetRemovalGate is asked before marked containers are removed: one may be in use again by now.
func (j *ContainerParityJob) SetRemovalGate(gate RemovalGate) { j.older = gate }

// SetBackupPurger makes each leading run purge the retained service backups that are due.
func (j *ContainerParityJob) SetBackupPurger(purger RetainedBackupPurger) { j.purger = purger }

// RunOnce checks once, as leader only. A failed read changes nothing: it says
// nothing about parity, so an open alert stays open.
func (j *ContainerParityJob) RunOnce(ctx context.Context) {
	if !isLeader(ctx, j.leader) {
		return
	}
	j.sweep(ctx)
	j.purgeBackups(ctx)
	parity, err := j.checker.ContainerParity(ctx)
	if err != nil {
		log.Printf("WARN: container parity check: %v", err)
		return
	}
	change := j.alerts.Track("", ContainerParityMetric, !parity.Clean(), func() domain.Alert {
		now := time.Now()
		return domain.Alert{
			ID: fmt.Sprintf("container-parity-%d", now.UnixNano()), Severity: containerParitySeverity,
			Message: fmt.Sprintf("Project containers disagree with the databases they mirror: %d unresolved sync errors, %d databases without a container, %d with a missing container, %d out of step (see container_sync_errors and the failed-migration and stuck-container-delete runbooks)",
				parity.UnresolvedErrors, parity.MissingContainerID, parity.DanglingContainerID, parity.Drift),
			Timestamp: &domain.FlexTime{Time: now},
		}
	})
	j.notify(ctx, change)
}

func (j *ContainerParityJob) notify(ctx context.Context, change AlertChange) {
	if j.notifier != nil && (change.Raised != nil || change.Resolved != nil) {
		j.notifier.Notify(ctx, change)
	}
}

// sweep removes marked containers. A failed sweep is logged and never hides the check.
func (j *ContainerParityJob) sweep(ctx context.Context) {
	if j.sweeper == nil || j.older.mayRemove(ctx) != nil {
		return
	}
	removed, err := j.sweeper.SweepDeletedContainers(ctx)
	if err != nil {
		log.Printf("WARN: container sweep: %v", err)
		return
	}
	if removed > 0 {
		log.Printf("container sweep removed %d marked containers", removed)
	}
}

// purgeBackups removes due retained backups. A failed purge is logged and never hides the check.
func (j *ContainerParityJob) purgeBackups(ctx context.Context) {
	if j.purger == nil {
		return
	}
	purged, err := j.purger.PurgeDue(ctx)
	if err != nil {
		log.Printf("WARN: retained service backup purge: %v", err)
	}
	if purged > 0 {
		log.Printf("retained service backup purge removed %d backups", purged)
	}
	j.trackStuckBackups(ctx)
}

// trackStuckBackups keeps one platform alert open while any retained backup has failed to purge repeatedly.
// A failed count changes nothing: it says nothing about whether the backups are stuck.
func (j *ContainerParityJob) trackStuckBackups(ctx context.Context) {
	stuck, err := j.purger.Stuck(ctx)
	if err != nil {
		log.Printf("WARN: count stuck retained service backups: %v", err)
		return
	}
	change := j.alerts.Track("", RetainedBackupPurgeMetric, stuck > 0, func() domain.Alert {
		now := time.Now()
		return domain.Alert{
			ID: fmt.Sprintf("retained-backup-purge-%d", now.UnixNano()), Severity: containerParitySeverity,
			Message:   fmt.Sprintf("%d retained service backups of deleted projects keep failing to purge (see the last_error of each in the retained backups table)", stuck),
			Timestamp: &domain.FlexTime{Time: now},
		}
	})
	j.notify(ctx, change)
}

// Start runs the check now and every interval until stop is called; stop
// returns once the running check has ended.
func (j *ContainerParityJob) Start(ctx context.Context, every time.Duration) func() {
	ctx, cancel := context.WithCancel(ctx)
	var done sync.WaitGroup
	done.Add(1)
	go func() {
		defer done.Done()
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			j.RunOnce(ctx)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return func() {
		cancel()
		done.Wait()
	}
}
