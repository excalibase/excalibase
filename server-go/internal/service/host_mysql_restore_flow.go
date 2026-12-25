package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// Restore builds a new project from the source's runs at the requested point,
// on its organisation's plan, and registers it once a query answers.
func (a *HostMySQLBackupAdapter) Restore(ctx context.Context, inst *domain.DatabaseInstance, req domain.RestoreRequest) (*domain.ProvisioningResponse, error) {
	switch {
	case !a.BackupsConfigured():
		return nil, ErrBackupStorageNotConfigured
	case a.registrar == nil:
		return nil, ErrProjectRegistrarNotConfigured
	case a.probe == nil:
		return nil, ErrDatabaseProbeNotConfigured
	}
	if err := assertProjectIDAvailable(a.instances, req.TargetProjectID); err != nil {
		return nil, err
	}
	restore, err := a.planRestore(ctx, inst, req)
	if err != nil {
		return nil, err
	}
	if backup := restore.plan.Backup; backup != nil && backup.Enabled {
		if backup.Schedule, err = config.MySQLBackupSchedule(restore.plan.Tier); err != nil {
			return nil, err
		}
	}
	pc := provisioner.NewProvisionContext(nil, nil)
	restored, err := a.restoreInto(ctx, pc, inst, req, restore)
	if err != nil {
		return nil, failRestore(ctx, pc, a.instances, &domain.DatabaseInstance{ProjectID: req.TargetProjectID}, err)
	}
	return &domain.ProvisioningResponse{
		ProjectID: restored.ProjectID, ProjectName: restored.ProjectName, Status: restored.Status,
		CurrentStage: restored.CurrentStage, Namespace: restored.Namespace, Host: restored.Host,
		Port: restored.Port, DatabaseName: restored.DatabaseName, CreatedAt: restored.CreatedAt,
	}, nil
}

func (a *HostMySQLBackupAdapter) restoreInto(ctx context.Context, pc *provisioner.ProvisionContext, inst *domain.DatabaseInstance,
	req domain.RestoreRequest, restore plannedRestore) (*domain.DatabaseInstance, error) {
	unlock, err := a.lock(ctx, req.TargetProjectID)
	if err != nil {
		return nil, err
	}
	defer unlock()
	container, err := a.build(ctx, pc, req.TargetProjectID, restore)
	if err != nil {
		return nil, err
	}
	restored := hostMySQLRestoredRow(inst, req, container, restore.plan)
	if err := registerVerifiedProject(ctx, pc, a.registrar, a.instances, a.probe, restored, RegistrationOptions{}); err != nil {
		return nil, err
	}
	return restored, nil
}

// hostMySQLRestoredRow is the copy's project row: the source's org, owner,
// database and version, on the plan it was sized by.
func hostMySQLRestoredRow(src *domain.DatabaseInstance, req domain.RestoreRequest, container string, plan RestorePlan) *domain.DatabaseInstance {
	database := src.DatabaseName
	if database == "" {
		database = defaultRestoreDatabase
	}
	port := 3306
	restored := &domain.DatabaseInstance{
		ProjectID: req.TargetProjectID, Infra: domain.NewInfraNames(req.TargetProjectID), ProjectName: req.NewProjectName, OrgID: src.OrgID, OwnerID: src.OwnerID,
		DBType: domain.MySQL, Tier: plan.Tier, DeploymentMode: domain.ModeDocker, Namespace: container, Host: container,
		Port: &port, DatabaseName: database, Username: provisioner.MySQLUserAdmin, SSLMode: domain.MySQLSSLMode,
		Copies: intPtr(1), MySQLVersion: src.MySQLVersion, StorageClass: src.StorageClass, StorageSize: plan.Config.StorageSize,
		RestoredFromProjectID: src.ProjectID, RestoredFromBackupID: req.BackupID,
		CreatedAt: &domain.FlexTime{Time: time.Now()},
	}
	if backup := plan.Backup; backup != nil {
		restored.BackupEnabled = boolPtr(backup.Enabled)
		restored.BackupSchedule = backup.Schedule
		restored.BackupRetentionDays = intPtr(backup.Retention)
	}
	return restored
}

// The in-place target names the runs by id and server, so ReplaceDatabase
// finds them again after the safety backup added one.
const (
	hostTargetBase   = "base"
	hostTargetCover  = "cover"
	hostTargetPoint  = "point"
	hostTargetReplay = "replay"
	// hostTargetShippedTo is set when the point is past the newest run of
	// its server and the shipped binlogs reach it (EXC-587).
	hostTargetShippedTo = "shippedTo"
)

// InPlaceRecoveryTarget resolves req against the project's own runs.
func (a *HostMySQLBackupAdapter) InPlaceRecoveryTarget(ctx context.Context, inst *domain.DatabaseInstance, req domain.RestoreRequest) (map[string]interface{}, error) {
	if err := a.mysql.RequireHostFirewall(ctx); err != nil {
		return nil, err
	}
	runs, marks, err := a.catalog(ctx, inst.ProjectID)
	if err != nil {
		return nil, err
	}
	point, err := resolveHostMySQLPoint(runs, marks, req)
	if err != nil {
		return nil, err
	}
	if _, err := a.planLoad(ctx, inst.ProjectID, point); err != nil {
		return nil, err
	}
	// Before writes close and before the safety copy.
	if err := a.requireReplayFits(ctx, inst, runs, marks, point); err != nil {
		return nil, err
	}
	return map[string]interface{}{
		hostTargetBase:      hostMySQLRunDirectory(point.Base.ID, point.Base.Server),
		hostTargetCover:     hostMySQLRunDirectory(point.Cover.ID, point.Cover.Server),
		hostTargetPoint:     point.Point.UTC().Format(time.RFC3339),
		hostTargetReplay:    point.Replay,
		hostTargetShippedTo: point.ShippedTo,
	}, nil
}

// TakeSafetyBackup backs the running database up and names the run.
func (a *HostMySQLBackupAdapter) TakeSafetyBackup(ctx context.Context, inst *domain.DatabaseInstance) (string, error) {
	ref, err := a.TriggerManual(ctx, inst)
	if err != nil {
		return "", err
	}
	return ref.ID, nil
}

// AdmitCustomers has nothing to open: ReplaceDatabase holds no customer out of a MySQL database.
func (a *HostMySQLBackupAdapter) AdmitCustomers(context.Context, *domain.DatabaseInstance) error {
	return nil
}

// ReplaceDatabase removes the project's container, its data with it, and
// builds it again under the same name from target. The safety backup taken
// before is what a failure is rolled back to.
func (a *HostMySQLBackupAdapter) ReplaceDatabase(ctx context.Context, inst *domain.DatabaseInstance, target map[string]interface{}) error {
	point, err := a.pointOf(ctx, inst, target)
	if err != nil {
		return notReplaced(err)
	}
	restore, err := a.planRestoreAt(ctx, inst, point)
	if err != nil {
		return notReplaced(err)
	}
	unlock, err := a.lock(ctx, inst.ProjectID)
	if err != nil {
		return notReplaced(err)
	}
	defer unlock()
	// Last before the data goes: the rebuilt database must be able to start.
	if err := a.mysql.RequireHostFirewall(ctx); err != nil {
		return notReplaced(err)
	}
	removal, cancel := removalContext(ctx)
	defer cancel()
	if err := a.mysql.RemoveData(removal, inst.ProjectID); err != nil {
		return a.keptAfterFailedRemoval(removal, inst, restore, fmt.Errorf("remove the project's database: %w", err))
	}
	pc := provisioner.NewProvisionContext(nil, nil)
	if _, err := a.build(ctx, pc, inst.ProjectID, restore); err != nil {
		// The proxy starts a refused container once the firewall is healthy: not an empty database.
		if errors.Is(err, provisioner.ErrHostFirewallDown) {
			if removeErr := a.mysql.RemoveData(context.WithoutCancel(ctx), inst.ProjectID); removeErr != nil {
				log.Printf("mysql restore %s: remove the empty database: %v", inst.ProjectID, removeErr)
			}
		}
		return err
	}
	return nil
}

// ReviveDatabase has the database serving over its data volume before
// anything else, whatever became of its container: only a database that serves
// can be copied. See DatabaseReviver.
func (a *HostMySQLBackupAdapter) ReviveDatabase(ctx context.Context, inst *domain.DatabaseInstance) error {
	state, err := a.docker.ContainerState(ctx, provisioner.MySQLContainerName(inst.ProjectID))
	if err != nil || (state.Found && state.Running) {
		return err
	}
	image, err := hostMySQLImage(inst)
	if err != nil {
		return err
	}
	if a.plans == nil {
		return ErrRestorePlanNotConfigured
	}
	plan, err := a.plans.RestorePlan(ctx, inst)
	if err != nil {
		return fmt.Errorf("size the container of %s: %w", inst.ProjectID, err)
	}
	// With no volume there is no data, and nothing to start.
	_, err = a.mysql.StartOverData(ctx, inst.ProjectID, image, plan.Config)
	return err
}

// DatabaseIdentity names the project's database container. See DatabaseIdentifier.
func (a *HostMySQLBackupAdapter) DatabaseIdentity(ctx context.Context, inst *domain.DatabaseInstance) (string, bool, error) {
	state, err := a.docker.ContainerState(ctx, provisioner.MySQLContainerName(inst.ProjectID))
	return state.ID, state.Found, err
}

// keptAfterFailedRemoval brings the database back when its data outlived a
// removal that failed: it is then "not replaced". Data that cannot be read or
// started is unverified; data that is gone is the failure it was.
func (a *HostMySQLBackupAdapter) keptAfterFailedRemoval(ctx context.Context, inst *domain.DatabaseInstance, restore plannedRestore, cause error) error {
	found, err := a.mysql.StartOverData(ctx, inst.ProjectID, restore.image, restore.plan.Config)
	switch {
	case err != nil:
		return unverified(cause, err)
	case !found:
		return cause
	}
	return notReplaced(cause)
}

// WaitHostFirewall waits for the database to be able to start again. See HostFirewallWaiter.
func (a *HostMySQLBackupAdapter) WaitHostFirewall(ctx context.Context) error {
	return a.mysql.WaitHostFirewall(ctx, restoreRollbackFirewallPoller)
}

// pointOf finds the runs a target names.
func (a *HostMySQLBackupAdapter) pointOf(ctx context.Context, inst *domain.DatabaseInstance, target map[string]interface{}) (hostMySQLPoint, error) {
	base, _ := target[hostTargetBase].(string)
	cover, _ := target[hostTargetCover].(string)
	raw, _ := target[hostTargetPoint].(string)
	replay, _ := target[hostTargetReplay].(bool)
	shippedTo, _ := target[hostTargetShippedTo].(string)
	when, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return hostMySQLPoint{}, fmt.Errorf("in-place restore %s: unreadable restore point %q", inst.ProjectID, raw)
	}
	runs, err := a.listRuns(ctx, inst.ProjectID)
	if err != nil {
		return hostMySQLPoint{}, err
	}
	point := hostMySQLPoint{Point: when, Replay: replay, ShippedTo: shippedTo}
	for _, run := range completedHostMySQLRuns(runs) {
		directory := hostMySQLRunDirectory(run.ID, run.Server)
		if directory == base {
			point.Base = run
		}
		if directory == cover {
			point.Cover = run
		}
	}
	if point.Base.ID == "" || point.Cover.ID == "" {
		return hostMySQLPoint{}, fmt.Errorf("in-place restore %s: backup %s is no longer in the bucket", inst.ProjectID, base)
	}
	return point, nil
}

// planRestoreAt is planRestore for a point already resolved.
func (a *HostMySQLBackupAdapter) planRestoreAt(ctx context.Context, inst *domain.DatabaseInstance, point hostMySQLPoint) (plannedRestore, error) {
	if a.plans == nil {
		return plannedRestore{}, ErrRestorePlanNotConfigured
	}
	image, err := hostMySQLImage(inst)
	if err != nil {
		return plannedRestore{}, err
	}
	load, err := a.planLoad(ctx, inst.ProjectID, point)
	if err != nil {
		return plannedRestore{}, err
	}
	plan, err := a.plans.RestorePlan(ctx, inst)
	if err != nil {
		return plannedRestore{}, fmt.Errorf("size the rebuilt container of %s: %w", inst.ProjectID, err)
	}
	return plannedRestore{load: load, image: image, plan: plan}, nil
}
