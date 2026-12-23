package service

import (
	"context"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// writeRegisteredRow writes the project's row and schedules its backups.
//
// A row this operation made earlier is scheduled first: its write turns the project ACTIVE, which must be the
// last thing that can fail (EXC-1165). Until then it reads PROVISIONING under the build's lease, and a build that
// dies in between is settled by the create's recovery, which stops the schedule too. A row still to be created
// (a restore) comes first: only its insert proves the id is not another project's, whose schedule it is. Its
// removal is registered before the schedule step, so a failure there leaves no row behind (EXC-1166).
func (s *ProvisioningService) writeRegisteredRow(ctx context.Context, inst *domain.DatabaseInstance,
	opts RegistrationOptions, pc *provisioner.ProvisionContext) error {
	if !opts.RowAlreadyCreated {
		if err := s.persistRow(ctx, inst, opts); err != nil {
			return err
		}
		projectID := inst.ProjectID
		// Last, because the row is the only record of the copy: it goes only once everything it records has gone.
		pc.RegisterLastCleanup(unverifiedRowCleanup, func(context.Context) error {
			return s.store.Delete(projectID)
		})
		return s.scheduleBackups(ctx, inst, pc)
	}
	if err := s.scheduleBackups(ctx, inst, pc); err != nil {
		return err
	}
	// Written while the lease is held and before the project reads ACTIVE: the idle pause judges an ACTIVE
	// project by it, and a retried project was created long ago.
	if s.activity != nil {
		s.activity.Record(ctx, inst.ProjectID, activitySourceFor(inst))
	}
	return s.persistRow(ctx, inst, opts)
}

func (s *ProvisioningService) persistRow(ctx context.Context, inst *domain.DatabaseInstance, opts RegistrationOptions) error {
	err := s.persistProjectRow(ctx, inst, opts)
	if err != nil && opts.RowAlreadyCreated && !opts.Unverified {
		if err = s.confirmActivation(inst, err, false); err == nil {
			inst.NoDatabase = false // the write that landed recorded the database too
		}
	}
	if err != nil {
		return fmt.Errorf("persist project row: %w", err)
	}
	return nil
}

// persistProjectRow writes the registered project. Creating is the default so
// an id that is already registered is a conflict; only an operation that
// created the row itself earlier may update it.
//
// A create here is a new project taking one of its organisation's slots — a
// restore is a creation as much as a provision is — so it goes through the
// same limited insert, at the organisation's current plan. An update does
// not: the slot was taken when the provision pipeline inserted the row.
func (s *ProvisioningService) persistProjectRow(ctx context.Context, inst *domain.DatabaseInstance, opts RegistrationOptions) error {
	if opts.RowAlreadyCreated {
		if opts.AddingDatabase {
			return s.activateAddedDatabase(inst)
		}
		return s.store.UpdateIfStatus(inst, string(domain.StatusProvisioning)) // not one another pod settled
	}
	tier, err := s.orgTier(ctx, inst.OrgID)
	if err != nil {
		return err
	}
	inst.Tier = tier
	return s.createProjectRow(ctx, inst, tier)
}

// activateAddedDatabase turns a project created without a database ACTIVE and records its database in one
// write, so the database routes open only once there is a registered database behind them.
func (s *ProvisioningService) activateAddedDatabase(inst *domain.DatabaseInstance) error {
	databases, ok := s.store.(storage.ProjectDatabaseStore)
	if !ok {
		return errStoreCannotAddDatabase
	}
	if err := databases.ActivateAddedDatabase(inst, string(domain.StatusProvisioning)); err != nil {
		return fmt.Errorf("record the added database: %w", err)
	}
	inst.NoDatabase = false
	return nil
}
