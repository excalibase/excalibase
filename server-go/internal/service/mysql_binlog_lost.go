package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// What shipping cannot do is told to staff (EXC-1283). Logs that can no longer be saved leave a
// stretch with no way back: a new backup is started rather than waiting for the schedule.

const (
	mysqlShipPatience = time.Minute
	sweepFailedLog    = "ERROR: mysql binlog sweep %s: %v"
	// mysqlLostBackupGap is the least time between two backups a lost log starts.
	mysqlLostBackupGap = 24 * time.Hour
	// mysqlStuckAfter is how often one file must fail before staff hear of it.
	mysqlStuckAfter = 3

	mysqlLostMetric   = "database.backup.binlog-lost"
	mysqlLostMessage  = "MySQL project %s: part of its change log can no longer be saved; times after the last upload cannot be restored until a new backup"
	mysqlStuckMetric  = "database.backup.binlog-stuck"
	mysqlStuckMessage = "MySQL project %s: one file of its change log failed to upload three times; point-in-time restore stops before it"
	mysqlCutMetric    = "database.backup.binlog-unusable"
	mysqlCutMessage   = "MySQL project %s: a stored file of its change log is not whole or cannot be read; some times may not be restorable"
)

// mysqlBackupRetries are the waits after each try in a row that did not start a backup.
var mysqlBackupRetries = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute}

// backupTries counts the tries in a row that did not start, and when the next is due.
type backupTries struct {
	failed int
	next   time.Time
}

// unshippedFile is a binlog that was not stored.
type unshippedFile struct {
	file string
	err  error
}

func (u *unshippedFile) Error() string { return u.err.Error() }
func (u *unshippedFile) Unwrap() error { return u.err }

// fileFailures counts the passes in a row the same file failed.
type fileFailures struct {
	file  string
	count int
}

// SetAlerts wires the staff alerts.
func (s *MySQLBinlogSweep) SetAlerts(alerts *AlertingService, notifier AlertNotifier) {
	s.alerts, s.notifier = alerts, notifier
}

// turnOf runs one project's turn and waits for it only so long: a large upload goes on aside, and
// the project is left alone until it ends.
func (s *MySQLBinlogSweep) turnOf(ctx context.Context, inst *domain.DatabaseInstance) {
	s.mu.Lock()
	busy := s.busy[inst.ProjectID]
	s.busy[inst.ProjectID] = true
	s.mu.Unlock()
	if busy {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			delete(s.busy, inst.ProjectID)
		}()
		s.tend(ctx, inst)
	}()
	select {
	case <-done:
	case <-time.After(s.patience):
	}
}

// tend is one project's turn: shipping first, then, apart from it, a few old files.
func (s *MySQLBinlogSweep) tend(ctx context.Context, inst *domain.DatabaseInstance) {
	if runningKubeMySQLWithBackups(inst) {
		err := s.adapter.ShipBinlogs(ctx, inst)
		if err != nil {
			log.Printf(sweepFailedLog, inst.ProjectID, err)
		}
		s.watch(ctx, inst, err)
	}
	s.checkStored(ctx, inst)
}

// checkStored checks old files, of stopped projects too. A cut is told to staff, stays open until
// they close it, and a running database is backed up at once.
func (s *MySQLBinlogSweep) checkStored(ctx context.Context, inst *domain.DatabaseInstance) {
	var report checkReport
	if !s.allChecked(inst.ProjectID) {
		var err error
		report, err = s.adapter.CheckStoredBinlogs(ctx, inst)
		if err != nil {
			log.Printf(sweepFailedLog, inst.ProjectID, err)
		} else if !report.Pending {
			s.rememberChecked(inst.ProjectID)
		}
	}
	if report.Lost {
		s.track(ctx, inst, mysqlCutMetric, mysqlCutMessage, true)
	}
	if s.backupOwed(inst.ProjectID, report.Lost) && runningKubeMySQLWithBackups(inst) {
		s.backupNow(ctx, inst)
	}
}

// allChecked is whether every old mark of the project has been checked. New marks are written
// checked, so it stays true.
func (s *MySQLBinlogSweep) allChecked(projectID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.checked[projectID]
}

func (s *MySQLBinlogSweep) rememberChecked(projectID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.checked[projectID] = true
}

// backupOwed is whether a cut still waits for its backup to start.
func (s *MySQLBinlogSweep) backupOwed(projectID string, cut bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cut {
		s.owed[projectID] = true
	}
	return s.owed[projectID]
}

// watch keeps the alerts in step with how shipping went.
func (s *MySQLBinlogSweep) watch(ctx context.Context, inst *domain.DatabaseInstance, shipped error) {
	lost := errors.Is(shipped, errBinlogLost)
	if lost {
		s.backupNow(ctx, inst)
	}
	if shipped == nil || lost {
		s.track(ctx, inst, mysqlLostMetric, mysqlLostMessage, lost)
	}
	var unshipped *unshippedFile
	if shipped == nil || errors.As(shipped, &unshipped) {
		s.track(ctx, inst, mysqlStuckMetric, mysqlStuckMessage, s.countFailure(inst.ProjectID, unshipped) >= mysqlStuckAfter)
	}
}

// countFailure is how many passes in a row unshipped's file has failed; nil is a pass that went well.
func (s *MySQLBinlogSweep) countFailure(projectID string, unshipped *unshippedFile) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if unshipped == nil {
		delete(s.failing, projectID)
		return 0
	}
	failures := s.failing[projectID]
	if failures.file != unshipped.file {
		failures = fileFailures{file: unshipped.file}
	}
	failures.count++
	s.failing[projectID] = failures
	return failures.count
}

func (s *MySQLBinlogSweep) track(ctx context.Context, inst *domain.DatabaseInstance, metric, message string, breached bool) {
	if s.alerts == nil {
		return
	}
	change := s.alerts.Track("", metric+"/"+inst.Namespace, breached, func() domain.Alert {
		now := s.now()
		return domain.Alert{
			ID:       fmt.Sprintf(diskAlertIDFormat, metric, inst.Namespace, now.UnixNano()),
			Severity: alertSeverityCritical, Timestamp: &domain.FlexTime{Time: now},
			Message: fmt.Sprintf(message, inst.ProjectID),
		}
	})
	if s.notifier != nil && (change.Raised != nil || change.Resolved != nil) {
		s.notifier.Notify(ctx, change)
	}
}

// backupNow starts a backup, asked again until one starts, waiting longer after each try; the gap
// to the next backup counts from a start that worked.
func (s *MySQLBinlogSweep) backupNow(ctx context.Context, inst *domain.DatabaseInstance) {
	s.mu.Lock()
	now := s.now()
	recent := now.Sub(s.started[inst.ProjectID]) < mysqlLostBackupGap
	if recent {
		delete(s.owed, inst.ProjectID)
	}
	due := !recent && !now.Before(s.tries[inst.ProjectID].next)
	s.mu.Unlock()
	if !due {
		return
	}
	err := s.adapter.TriggerAfterLoss(ctx, inst)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		s.started[inst.ProjectID] = now
		delete(s.tries, inst.ProjectID)
		delete(s.owed, inst.ProjectID)
		return
	}
	tries := s.tries[inst.ProjectID]
	tries.next = now.Add(mysqlBackupRetries[min(tries.failed, len(mysqlBackupRetries)-1)])
	tries.failed++
	s.tries[inst.ProjectID] = tries
	log.Printf("ERROR: mysql binlog sweep %s: backup after lost logs: %v", inst.ProjectID, err)
}
