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
	// mysqlLostBackupGap is the least time between two backups a lost log starts.
	mysqlLostBackupGap = 24 * time.Hour
	// mysqlStuckAfter is how often one file must fail before staff hear of it.
	mysqlStuckAfter = 3

	mysqlLostMetric   = "database.backup.binlog-lost"
	mysqlLostMessage  = "MySQL project %s: part of its change log can no longer be saved; times after the last upload cannot be restored until a new backup"
	mysqlStuckMetric  = "database.backup.binlog-stuck"
	mysqlStuckMessage = "MySQL project %s: one file of its change log failed to upload three times; point-in-time restore stops before it"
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

// tend is one project's turn.
func (s *MySQLBinlogSweep) tend(ctx context.Context, inst *domain.DatabaseInstance) {
	err := s.adapter.ShipBinlogs(ctx, inst)
	if err != nil {
		log.Printf("ERROR: mysql binlog sweep %s: %v", inst.ProjectID, err)
	}
	s.watch(ctx, inst, err)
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
	due := now.Sub(s.started[inst.ProjectID]) >= mysqlLostBackupGap && !now.Before(s.tries[inst.ProjectID].next)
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
		return
	}
	tries := s.tries[inst.ProjectID]
	tries.next = now.Add(mysqlBackupRetries[min(tries.failed, len(mysqlBackupRetries)-1)])
	tries.failed++
	s.tries[inst.ProjectID] = tries
	log.Printf("ERROR: mysql binlog sweep %s: backup after lost logs: %v", inst.ProjectID, err)
}
