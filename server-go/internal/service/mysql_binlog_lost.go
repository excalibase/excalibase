package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// Logs that can no longer be saved leave a stretch with no way back: staff are told, and a new
// backup is started rather than waiting for the schedule (EXC-1283).

const (
	mysqlShipTurn = 10 * time.Minute
	// mysqlLostBackupGap is the least time between two backups a lost log starts.
	mysqlLostBackupGap = 24 * time.Hour
	mysqlLostMetric    = "database.backup.binlog-lost"
	mysqlLostMessage   = "MySQL project %s: part of its change log can no longer be saved; times after the last upload cannot be restored until a new backup"
)

// SetAlerts wires the staff alert for logs that are lost.
func (s *MySQLBinlogSweep) SetAlerts(alerts *AlertingService, notifier AlertNotifier) {
	s.alerts, s.notifier = alerts, notifier
}

// tend is one project's turn.
func (s *MySQLBinlogSweep) tend(ctx context.Context, inst *domain.DatabaseInstance) {
	ctx, cancel := context.WithTimeout(ctx, s.turn)
	defer cancel()
	err := s.adapter.ShipBinlogs(ctx, inst)
	if err != nil {
		log.Printf("ERROR: mysql binlog sweep %s: %v", inst.ProjectID, err)
	}
	s.watchLost(ctx, inst, err)
}

// watchLost keeps the alert open while logs are lost. Any other failure says nothing either way.
func (s *MySQLBinlogSweep) watchLost(ctx context.Context, inst *domain.DatabaseInstance, shipped error) {
	lost := errors.Is(shipped, errBinlogLost)
	if s.alerts == nil || (shipped != nil && !lost) {
		return
	}
	change := s.alerts.Track("", mysqlLostMetric+"/"+inst.Namespace, lost, func() domain.Alert {
		now := s.now()
		return domain.Alert{
			ID:       fmt.Sprintf(diskAlertIDFormat, mysqlLostMetric, inst.Namespace, now.UnixNano()),
			Severity: alertSeverityCritical, Timestamp: &domain.FlexTime{Time: now},
			Message: fmt.Sprintf(mysqlLostMessage, inst.ProjectID),
		}
	})
	if s.notifier != nil && (change.Raised != nil || change.Resolved != nil) {
		s.notifier.Notify(ctx, change)
	}
	if change.Raised == nil || s.now().Sub(s.started[inst.ProjectID]) < mysqlLostBackupGap {
		return
	}
	s.started[inst.ProjectID] = s.now()
	if _, err := s.adapter.TriggerManual(ctx, inst); err != nil {
		log.Printf("ERROR: mysql binlog sweep %s: backup after lost logs: %v", inst.ProjectID, err)
	}
}
