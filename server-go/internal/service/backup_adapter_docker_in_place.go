package service

import (
	"context"
	"errors"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/containerd/errdefs"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// A single host's project restored in place (EXC-593): its own container is
// rebuilt from its backups under the same name and host port. A DocumentDB
// project's gateway is rebuilt too, keeping its port and certificate (EXC-594).

var _ InPlaceCluster = (*DockerBackupAdapter)(nil)

// inPlaceRequestKey holds the request, pinned to its base backup, in the
// target an in-place restore carries from resolution to replacement.
const inPlaceRequestKey = "request"

// errInPlaceTargetMalformed is a target this adapter did not resolve.
var errInPlaceTargetMalformed = errors.New("the in-place restore target carries no request")

// InPlaceRecoveryTarget resolves req against the project's own backups before
// anything changes. See InPlaceCluster.
func (a *DockerBackupAdapter) InPlaceRecoveryTarget(ctx context.Context, inst *domain.DatabaseInstance, req domain.RestoreRequest) (map[string]interface{}, error) {
	a.mu.RLock()
	dc := a.docker
	a.mu.RUnlock()
	if dc != nil {
		if err := provisioner.RequireHostFirewall(ctx, dc); err != nil {
			return nil, err
		}
	}
	base, err := a.resolveForRequest(ctx, inst, req)
	if err != nil {
		return nil, err
	}
	pinned := req
	pinned.BackupID = base.ID
	return map[string]interface{}{inPlaceRequestKey: pinned}, nil
}

// WaitHostFirewall waits for the database to be able to start again. See HostFirewallWaiter.
func (a *DockerBackupAdapter) WaitHostFirewall(ctx context.Context) error {
	a.mu.RLock()
	dc := a.docker
	a.mu.RUnlock()
	if dc == nil {
		return nil
	}
	return provisioner.WaitHostFirewall(ctx, dc, restoreRollbackFirewallPoller)
}

// TakeSafetyBackup backs the running database up and names the backup.
func (a *DockerBackupAdapter) TakeSafetyBackup(ctx context.Context, inst *domain.DatabaseInstance) (string, error) {
	ref, err := a.TriggerManual(ctx, inst)
	if err != nil {
		return "", err
	}
	return ref.ID, nil
}

// ReplaceDatabase rebuilds the project's container from target and records
// it on the project. See InPlaceCluster.
func (a *DockerBackupAdapter) ReplaceDatabase(ctx context.Context, inst *domain.DatabaseInstance, target map[string]interface{}) error {
	req, ok := target[inPlaceRequestKey].(domain.RestoreRequest)
	if !ok {
		return notReplaced(errInPlaceTargetMalformed)
	}
	a.mu.RLock()
	dc, plans := a.docker, a.plans
	a.mu.RUnlock()
	if dc == nil {
		return notReplaced(errors.New("docker restore: docker client not configured (call SetDockerClient)"))
	}
	plan, limits, err := restorePlanOf(ctx, plans, inst)
	if err != nil {
		return notReplaced(err)
	}
	ports, err := a.heldPorts(ctx, inst.ProjectID, inst.DocumentDB)
	if err != nil {
		return notReplaced(err)
	}
	gatewayTLS, err := keptGatewayTLS(ctx, dc, inst)
	if err != nil {
		return notReplaced(err)
	}
	// Last before the old database goes: the new one must be able to start.
	if err := provisioner.RequireHostFirewall(ctx, dc); err != nil {
		return notReplaced(err)
	}
	// No sweep may ship the old database's WAL once the rebuild is on record: it would land among the new one's.
	held := a.shippingLock(inst.ProjectID)
	held.Lock()
	release := sync.OnceFunc(held.Unlock)
	defer release()
	forget, err := a.retireContainer(ctx, dc, inst)
	if err != nil {
		// A run that lost its project asked nothing of the engine, and starts nothing either.
		kept := notReplaced(err)
		if !errors.Is(err, errRunLost) {
			kept = keptAfterFailedRemoval(ctx, dc, inst, limits, gatewayTLS, err)
		}
		if errors.Is(kept, ErrDatabaseNotReplaced) && forget != nil {
			if err := forget(); err != nil {
				log.Printf("in-place restore %s: forget the rebuild that did not happen: %v", inst.ProjectID, err)
			}
		}
		return kept
	}
	release()
	if err := mayGoOnRemoved(ctx); err != nil {
		return err
	}
	seeded, err := a.recoverContainer(ctx, dc, inst, req, recoveryTarget{
		projectID:     inst.ProjectID,
		containerName: provisioner.DatabaseContainerName(inst.ProjectID),
		limits:        limits,
		ports:         ports,
		command:       provisioner.PostgresCommand(plan.Config),
		shut:          true,
	})
	if err != nil {
		return err
	}
	if err := a.bringUp(ctx, dc, seeded, backupsOn(inst)); err != nil {
		// The proxy starts a refused container once the firewall is healthy: not this one, nobody is waiting for it.
		if errors.Is(err, provisioner.ErrHostFirewallDown) {
			if removeErr := dc.RemoveContainer(context.WithoutCancel(ctx), seeded.containerID); removeErr != nil {
				log.Printf("in-place restore %s: remove %s: %v", inst.ProjectID, seeded.containerID, removeErr)
			}
		}
		return err
	}
	if err := rebuildGateway(ctx, dc, inst, seeded, gatewayTLS); err != nil {
		return err
	}
	return a.recordContainer(inst, seeded.containerID)
}

// keptGatewayTLS is what a DocumentDB project's gateway presents now, read
// before anything is replaced; nil when it has no gateway to keep.
func keptGatewayTLS(ctx context.Context, dc provisioner.DockerClient, inst *domain.DatabaseInstance) (*provisioner.GatewayTLS, error) {
	if !inst.DocumentDB {
		return nil, nil
	}
	kept, found, err := provisioner.ReadDocumentDBGatewayTLS(ctx, dc, inst.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("read the DocumentDB gateway's certificate: %w", err)
	}
	if !found {
		return nil, nil
	}
	return &kept, nil
}

// gatewayStartAttempts bounds the starts of a rebuilt gateway the firewall refuses.
const gatewayStartAttempts = 3

// rebuildGateway gives a rebuilt DocumentDB project its gateway again, with
// the certificate it had, or a new one when it had no gateway. The old
// database is gone by now, so a refusal of the host firewall is waited out and
// the start made again, never skipped: the engine proxy refuses a tenant's
// start for as long as the firewall reads unhealthy, which it may for a moment
// after the database's own start changed the host's network.
func rebuildGateway(ctx context.Context, dc provisioner.DockerClient, inst *domain.DatabaseInstance, seeded recovered, kept *provisioner.GatewayTLS) error {
	if !inst.DocumentDB {
		return nil
	}
	var err error
	for attempt := 1; attempt <= gatewayStartAttempts; attempt++ {
		if err = provisioner.WaitHostFirewall(ctx, dc, restoreFirewallPoller); err != nil {
			break
		}
		if err = startGateway(ctx, dc, inst.ProjectID, seeded, kept); !errors.Is(err, provisioner.ErrHostFirewallDown) {
			break
		}
	}
	if err != nil {
		return fmt.Errorf("start the rebuilt DocumentDB gateway: %w", err)
	}
	return nil
}

func startGateway(ctx context.Context, dc provisioner.DockerClient, projectID string, seeded recovered, kept *provisioner.GatewayTLS) error {
	limits := seeded.spec.gatewayLimits()
	// A shut database is not listened for: AdmitCustomers starts the gateway again once it opens (EXC-1293).
	if seeded.spec.shut {
		return provisioner.StartShutDocumentDBGateway(ctx, dc, projectID, seeded.containerID, limits, kept)
	}
	if kept == nil {
		return provisioner.StartDocumentDBGateway(ctx, dc, projectID, seeded.containerID, limits)
	}
	return provisioner.StartDocumentDBGatewayWithTLS(ctx, dc, projectID, seeded.containerID, limits, *kept)
}

// retireContainer ships what the running database archived since the safety
// backup, records the rebuild, then removes its container and data. forget
// takes the record back, and is nil where none was made. The caller holds the
// project's shipping lock.
func (a *DockerBackupAdapter) retireContainer(ctx context.Context, dc provisioner.DockerClient, inst *domain.DatabaseInstance) (forget func() error, err error) {
	state, err := dc.ContainerState(ctx, inst.Namespace)
	if err != nil {
		return nil, fmt.Errorf("inspect the project's database: %w", err)
	}
	// One that died after it was copied holds WAL no store has, and can ship it once it runs again.
	if state.Found && !state.Running && backupsOn(inst) && !lastWALExpendable(ctx) {
		return nil, fmt.Errorf("%w: the database stopped after it was copied", ErrWALNotArchived)
	}
	if state.Running && backupsOn(inst) {
		if err := a.shipLastWAL(ctx, dc, inst); err != nil {
			return nil, fmt.Errorf("ship the database's last WAL before replacing it: %w", err)
		}
	}
	if forget, err = a.noteReplaced(ctx, inst.ProjectID); err != nil {
		return nil, err
	}
	// Podman refuses to remove a container another joined: the gateway first.
	containers := []string{inst.Namespace, provisioner.DatabaseContainerName(inst.ProjectID)}
	if inst.DocumentDB {
		containers = append([]string{provisioner.DocumentDBGatewayName(inst.ProjectID)}, containers...)
	}
	removal, cancel := removalContext(ctx)
	defer cancel()
	// A container has no version to delete at. The reopen waits for the same turn, so that nothing opens the
	// database between this look and its removal (EXC-1395).
	done, err := a.openingTurn(removal, inst.ProjectID)
	if err != nil {
		return forget, err
	}
	defer done()
	if err := mayGoOn(removal); err != nil {
		return forget, err
	}
	// Inspected again: it may have started while this waited for its turn.
	if state, err = dc.ContainerState(removal, inst.Namespace); err != nil {
		return forget, fmt.Errorf("inspect the project's database: %w", err)
	}
	// A run that had lost its lease may have opened it since this one closed it.
	if inRun(ctx) && state.Running && takesLogins(removal, containerSQL(dc, state.ID)) {
		return forget, errDatabaseNotShut
	}
	for _, container := range containers {
		if err := dc.RemoveContainer(removal, container); err != nil {
			return forget, fmt.Errorf("remove the project's database: %w", err)
		}
	}
	return forget, nil
}

// shipLastWAL ships what a database about to be replaced still holds. One a restore left before it was given an
// archive has nothing to ship, and must not stand in the way of the way back. Only the engine saying there is no
// such directory counts: the directory lives and dies with its container, which a recreate copies it from.
func (a *DockerBackupAdapter) shipLastWAL(ctx context.Context, dc provisioner.DockerClient, inst *domain.DatabaseInstance) error {
	archive, err := dc.CopyFromContainer(ctx, inst.Namespace, walArchivePath)
	if errdefs.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := archive.Close(); err != nil {
		return err
	}
	closeErr := a.closeWAL(ctx, inst)
	// One still in recovery has committed nothing of its own. No other silence says that.
	if errors.Is(closeErr, errWALNotSwitched) {
		if recovering, err := askDatabase(ctx, dc, inst, "SELECT pg_is_in_recovery();\n"); err == nil && recovering == "t" {
			closeErr = nil
		}
	}
	if closeErr != nil && lastWALExpendable(ctx) {
		log.Printf("in-place restore %s: the last WAL is given up: %v", inst.ProjectID, closeErr)
		closeErr = nil
	}
	return errors.Join(a.shipHeld(ctx, inst), closeErr)
}

// ReviveDatabase starts a stopped database container before anything else, so
// that its data can be copied. A removed one is set up again over its data volume; one without a volume of
// its own took its data with it.
// See DatabaseReviver.
func (a *DockerBackupAdapter) ReviveDatabase(ctx context.Context, inst *domain.DatabaseInstance) error {
	a.mu.RLock()
	dc := a.docker
	a.mu.RUnlock()
	if dc == nil {
		return errDockerRestoreNotConfigured
	}
	state, err := dc.ContainerState(ctx, provisioner.DatabaseContainerName(inst.ProjectID))
	if err != nil {
		return err
	}
	if !state.Found {
		return a.bringBackRemoved(ctx, dc, inst)
	}
	if err := a.followContainer(ctx, dc, inst, state.ID); err != nil {
		return err
	}
	if state.Running {
		return nil
	}
	return provisioner.StartHoldingPort(ctx, dc, restoreStartPoller, state.ID)
}

// followContainer points a row that names a container the engine no longer has
// at the one standing under the project's name, so that the copy is taken of
// it. A failed restore leaves such a row.
func (a *DockerBackupAdapter) followContainer(ctx context.Context, dc provisioner.DockerClient, inst *domain.DatabaseInstance, standing string) error {
	if inst.Namespace == standing {
		return nil
	}
	named, err := dc.ContainerState(ctx, inst.Namespace)
	if err != nil || named.Found {
		return err
	}
	return a.recordContainer(inst, standing)
}

// DatabaseIdentity names the project's database container. See DatabaseIdentifier.
func (a *DockerBackupAdapter) DatabaseIdentity(ctx context.Context, inst *domain.DatabaseInstance) (string, bool, error) {
	a.mu.RLock()
	dc := a.docker
	a.mu.RUnlock()
	if dc == nil {
		return "", false, errDockerRestoreNotConfigured
	}
	state, err := dc.ContainerState(ctx, provisioner.DatabaseContainerName(inst.ProjectID))
	if err != nil || state.Found {
		return state.ID, state.Found, err
	}
	// A recreate that stopped half way left the data in the container the row
	// names, under another name: there is a database, and it is not replaced uncopied.
	state, err = dc.ContainerState(ctx, inst.Namespace)
	return state.ID, state.Found, err
}

// keptAfterFailedRemoval reads back what a removal that failed left. A database
// still there is started again, its gateway with it, and is "not replaced";
// one that cannot be read or started is unverified; one that is gone is the
// failure it was.
func keptAfterFailedRemoval(ctx context.Context, dc provisioner.DockerClient, inst *domain.DatabaseInstance,
	limits provisioner.ContainerLimits, kept *provisioner.GatewayTLS, cause error) error {
	ctx, cancel := removalContext(ctx)
	defer cancel()
	state, err := dc.ContainerState(ctx, provisioner.DatabaseContainerName(inst.ProjectID))
	if err != nil {
		return unverified(cause, err)
	}
	if !state.Found {
		return cause
	}
	if !state.Running {
		if err := dc.StartContainer(ctx, state.ID); err != nil {
			return unverified(cause, err)
		}
	}
	if err := keepGateway(ctx, dc, inst, state.ID, limits, kept); err != nil {
		return unverified(cause, err)
	}
	return notReplaced(cause)
}

// keepGateway gives a DocumentDB database that stayed its gateway back.
func keepGateway(ctx context.Context, dc provisioner.DockerClient, inst *domain.DatabaseInstance, database string,
	limits provisioner.ContainerLimits, kept *provisioner.GatewayTLS) error {
	if !inst.DocumentDB {
		return nil
	}
	gateway, err := dc.ContainerState(ctx, provisioner.DocumentDBGatewayName(inst.ProjectID))
	if err != nil || (gateway.Found && gateway.Running) {
		return err
	}
	_, share := provisioner.DocumentDBLimits(limits)
	if kept == nil {
		return provisioner.StartDocumentDBGateway(ctx, dc, inst.ProjectID, database, share)
	}
	return provisioner.StartDocumentDBGatewayWithTLS(ctx, dc, inst.ProjectID, database, share, *kept)
}

// recordContainer points the project at its rebuilt container.
func (a *DockerBackupAdapter) recordContainer(inst *domain.DatabaseInstance, containerID string) error {
	a.mu.RLock()
	store := a.instances
	a.mu.RUnlock()
	if store == nil {
		return errors.New("docker restore: instance store not configured")
	}
	row, err := store.FindByProjectID(inst.ProjectID)
	if err != nil {
		return storage.ReadFailed(theProject, err)
	}
	if row == nil {
		return fmt.Errorf("read project %s: %w", inst.ProjectID, errors.Join(err, ErrProjectNotFound))
	}
	row.Namespace = containerID
	if err := store.Update(row); err != nil {
		return fmt.Errorf("record the rebuilt database of %s: %w", inst.ProjectID, err)
	}
	inst.Namespace = containerID
	return nil
}

var _ RestoreTargetChecker = (*DockerBackupAdapter)(nil)

// CheckRestoreTarget refuses a point no backup precedes, or one that has not
// happened yet. See RestoreTargetChecker.
func (a *DockerBackupAdapter) CheckRestoreTarget(ctx context.Context, inst *domain.DatabaseInstance, req domain.RestoreRequest) error {
	if byPosition(req) {
		_, err := a.positionBase(ctx, inst, req)
		return err
	}
	if err := a.refuseUnknownBackup(ctx, inst, req.BackupID); err != nil {
		return err
	}
	if req.TargetTime == nil {
		return nil
	}
	if req.TargetTime.After(time.Now()) {
		return &RestoreTargetError{Message: "the restore point is in the future"}
	}
	_, err := a.resolveSourceBackup(ctx, inst, req)
	return err
}

// refuseUnknownBackup refuses a named backup that is not a completed one of this project (EXC-1284), of any
// major: which major it is restored on is decided later. A project with backups off is refused further on.
func (a *DockerBackupAdapter) refuseUnknownBackup(ctx context.Context, inst *domain.DatabaseInstance, id string) error {
	if id == "" || !backupsOn(inst) {
		return nil
	}
	records, err := a.records.ListByProject(ctx, inst.ProjectID)
	if err != nil {
		return fmt.Errorf("read the backup records of %s: %w", inst.ProjectID, err)
	}
	for _, record := range records {
		if record.ID == id && record.Status == backupStatusCompleted {
			return nil
		}
	}
	return unknownBackup(id)
}

const (
	takesLoginsTries = 3
	takesLoginsPause = time.Second
)

// takesLogins says the database answered that neither a restore's close nor its rebuild keeps the network out.
// No answer is no proof: a broken database is what restores are for.
func takesLogins(ctx context.Context, run superuserSQL) bool {
	ctx, cancel := context.WithTimeout(ctx, openingTryLimit)
	defer cancel()
	for _, query := range []string{hbaOpenSQL, hbaAdmittedSQL} {
		out, err := run(ctx, query)
		// One failed call is not a database that does not answer.
		for again := 1; err != nil && again < takesLoginsTries && ctx.Err() == nil; again++ {
			time.Sleep(takesLoginsPause)
			out, err = run(ctx, query)
		}
		if err != nil || strings.TrimSpace(out) != "t" {
			return false
		}
	}
	return true
}
