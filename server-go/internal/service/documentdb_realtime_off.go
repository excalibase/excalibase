package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// OperationDocumentWatcherReconcile is the lease the realtime-off reconcile
// holds on a project while it removes the document watcher.
const OperationDocumentWatcherReconcile ProjectOperation = "document watcher reconcile"

// DocumentWatcherReport is what one pass with the documentdbrealtime feature
// off did.
type DocumentWatcherReport struct {
	// Removed counts the projects whose document watcher slot the pass dropped.
	Removed int
	Failed  []error
}

// dropDocumentWatcherSlotSQL drops the document watcher's slot once nothing
// streams from it, and names it when it did.
// The drop is in the select list, so it runs for the filtered row alone.
var dropDocumentWatcherSlotSQL = "SELECT slot_name, pg_drop_replication_slot(slot_name) FROM pg_replication_slots " +
	"WHERE slot_name = '" + config.DocumentDBWatcherSlot + "' AND NOT active"

// ReconcileDocumentWatchers, with the feature off, stops the document watcher
// of every running DocumentDB project and drops its slot, so turning the
// feature off leaves no watcher running and no slot holding WAL. The trigger,
// publication and grants stay: turning it on again needs no restart, and the
// next resume or set-up starts a watcher on a new slot. Changes in between
// are not delivered. With the feature on it does nothing.
func (s *ProvisioningService) ReconcileDocumentWatchers(ctx context.Context) DocumentWatcherReport {
	var report DocumentWatcherReport
	if s.documentDBRealtimeOn(ctx) {
		return report
	}
	instances, err := s.store.FindAll()
	if err != nil {
		report.Failed = append(report.Failed, fmt.Errorf(listProjectsFailed, err))
		return report
	}
	for _, inst := range instances {
		if inst == nil || !inst.DocumentDB || inst.Status != string(domain.StatusActive) {
			continue
		}
		removed, err := s.removeDocumentWatcherHeld(ctx, inst.ProjectID)
		if errors.Is(err, ErrProjectOperationRunning) {
			continue // the next pass converges
		}
		if err != nil {
			report.Failed = append(report.Failed, fmt.Errorf(projectStepFailed, inst.ProjectID, err))
			continue
		}
		if removed {
			report.Removed++
		}
	}
	return report
}

// removeDocumentWatcherHeld holds the project, so a restore or resume in
// flight is left to finish.
func (s *ProvisioningService) removeDocumentWatcherHeld(ctx context.Context, projectID string) (bool, error) {
	inst, release, err := s.holdProject(ctx, projectID, OperationDocumentWatcherReconcile, requireActive)
	if err != nil {
		return false, err
	}
	defer release()
	return s.removeDocumentWatcher(ctx, inst)
}

func (s *ProvisioningService) removeDocumentWatcher(ctx context.Context, inst *domain.DatabaseInstance) (bool, error) {
	if err := s.stopDocumentWatcher(ctx, inst); err != nil {
		return false, err
	}
	primary, err := s.currentPrimary(ctx, inst)
	if err != nil {
		return false, err
	}
	out, err := s.roleSQLExecer(inst.Namespace, primary)(ctx, documentDBPsqlQuery(dropDocumentWatcherSlotSQL), "")
	if err != nil {
		return false, fmt.Errorf("drop the document watcher's slot: %w", err)
	}
	return strings.Contains(out, config.DocumentDBWatcherSlot), nil
}

const (
	listProjectsFailed = "list projects: %w"
	projectStepFailed  = "project %s: %w"
)

// documentWatcherStopper is either platform's way to stop a document watcher.
type documentWatcherStopper interface {
	StopDocumentWatcher(ctx context.Context, namespace, projectID string) error
}

func (s *ProvisioningService) stopDocumentWatcher(ctx context.Context, inst *domain.DatabaseInstance) error {
	prov, ok := s.factory.Get(domain.PostgreSQL)
	if !ok {
		return nil
	}
	stopper, ok := prov.(documentWatcherStopper)
	if !ok {
		return nil
	}
	if err := stopper.StopDocumentWatcher(ctx, inst.Namespace, inst.ProjectID); err != nil {
		return fmt.Errorf("stop the document watcher: %w", err)
	}
	return nil
}

// logDocumentWatchers logs a pass that changed or failed something.
func logDocumentWatchers(report DocumentWatcherReport) {
	for _, failure := range report.Failed {
		log.Printf("ERROR: document watcher reconcile: %v", failure)
	}
	if report.Removed > 0 {
		log.Printf("document watcher reconcile: feature off, %d document watcher(s) removed with their slots", report.Removed)
	}
}

var (
	_ documentWatcherStopper = (*provisioner.PostgreSQLProvisioner)(nil)
	_ documentWatcherStopper = (*provisioner.DockerPostgreSQLProvisioner)(nil)
)
