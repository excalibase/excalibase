package service

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	overdueMetricPrefix = "backup.overdue:"
	// overdueReadLimit bounds one database's read, so a stuck one cannot stall the rest.
	overdueReadLimit = 20 * time.Second
)

type backupStandings interface {
	Standing(ctx context.Context, inst *domain.DatabaseInstance) (BackupStanding, error)
}

// BackupOverdueMonitor raises one platform alert per database that has had no finished backup for more
// than a day, or whose backups could not be read for that long (EXC-1335). It ends the alert when a
// backup finishes, or when the database no longer owes one.
type BackupOverdueMonitor struct {
	instances storage.InstanceStore
	backups   backupStandings
	alerts    *AlertingService
	notifier  AlertNotifier
	now       func() time.Time
	readLimit time.Duration
	// unreadableSince lives in memory: a restart starts that clock again, and an open alert stays.
	unreadableSince map[string]time.Time
}

func NewBackupOverdueMonitor(instances storage.InstanceStore, backups backupStandings, alerts *AlertingService, now func() time.Time) *BackupOverdueMonitor {
	return &BackupOverdueMonitor{instances: instances, backups: backups, alerts: alerts, now: now,
		readLimit: overdueReadLimit, unreadableSince: map[string]time.Time{}}
}

// SetNotifier sends every raised or resolved alert on; without one it is only recorded.
func (m *BackupOverdueMonitor) SetNotifier(notifier AlertNotifier) { m.notifier = notifier }

// StartLoop checks every interval on the leading replica and returns the stop.
func (m *BackupOverdueMonitor) StartLoop(ctx context.Context, leader LeaderChecker, interval time.Duration) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				leads, err := leader.IsLeader(ctx)
				if err != nil {
					log.Printf("backup overdue check: leadership: %v", err)
				} else if leads {
					m.Sample(ctx)
				}
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// Sample checks every database once. Projects or alerts that cannot be read change nothing.
func (m *BackupOverdueMonitor) Sample(ctx context.Context) {
	open, err := m.alerts.OpenPlatformMetrics(ctx)
	if err != nil {
		log.Printf("backup overdue check: %v", err)
		return
	}
	instances, err := m.instances.FindAll()
	if err != nil {
		log.Printf("backup overdue check: list projects: %v", err)
		return
	}
	owed := map[string]bool{}
	for _, inst := range instances {
		if ctx.Err() != nil {
			return
		}
		// A status between two states (a restore, a change) says nothing either way.
		owed[inst.ProjectID] = !stoppedForBackups(inst)
		if owesBackups(inst) {
			m.check(ctx, inst, open[overdueMetricPrefix+inst.ProjectID])
		}
	}
	for metric := range open {
		if project, ours := strings.CutPrefix(metric, overdueMetricPrefix); ours && !owed[project] {
			m.set(ctx, project, false, "")
			delete(m.unreadableSince, project)
		}
	}
}

// stoppedForBackups is a database that is paused, leaving, without backups or gone.
func stoppedForBackups(inst *domain.DatabaseInstance) bool {
	switch domain.ProvisioningStage(inst.Status) {
	case domain.StatusPaused, domain.StatusPausing, domain.StatusPendingDeletion:
		return true
	}
	return domain.IsDeletionStatus(inst.Status) || inst.NoDatabase || !backupsOn(inst)
}

func (m *BackupOverdueMonitor) check(ctx context.Context, inst *domain.DatabaseInstance, open bool) {
	readCtx, cancel := context.WithTimeout(ctx, m.readLimit)
	defer cancel()
	standing, err := m.backups.Standing(readCtx, inst)
	if err != nil {
		log.Printf("backup overdue check: project %s: %v", inst.ProjectID, err)
		since, failing := m.unreadableSince[inst.ProjectID]
		if !failing {
			m.unreadableSince[inst.ProjectID] = m.now()
		} else if !open && m.now().Sub(since) >= backupOwedAfter {
			m.set(ctx, inst.ProjectID, true, "The backups of project %s cannot be read for more than a day, so nothing says whether it is backed up. Check the platform's access to its backups")
		}
		return
	}
	delete(m.unreadableSince, inst.ProjectID)
	switch {
	case standing == BackupOverdue && !open:
		m.set(ctx, inst.ProjectID, true, "Project %s has had no finished backup for more than a day. Open its failed backups, fix the cause and take a backup")
	case (standing == BackupCurrent || standing == BackupNotOwed) && open:
		m.set(ctx, inst.ProjectID, false, "")
	}
}

// set opens or ends the project's alert; message names the project with %s.
func (m *BackupOverdueMonitor) set(ctx context.Context, project string, breached bool, message string) {
	now := m.now()
	change := m.alerts.Track("", overdueMetricPrefix+project, breached, func() domain.Alert {
		return domain.Alert{
			ID: fmt.Sprintf(expiryIDFormat, overdueMetricPrefix, project, now.UnixNano()), Severity: alertSeverityCritical,
			Message: fmt.Sprintf(message, project), Timestamp: &domain.FlexTime{Time: now},
		}
	})
	if m.notifier != nil && (change.Raised != nil || change.Resolved != nil) {
		m.notifier.Notify(ctx, change)
	}
}
