package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// The steps a suspension takes beyond pausing apps (EXC-845). Each is the
// platform's own teardown or lifecycle call for that surface, so a restore is
// the matching call and nothing needs recording.

// restoreGate decides, for each project an unsuspend would bring back, whether
// it may be served now. The admin's override lifts the guard for the restore
// itself, so the standing is read afresh and without it: a project awaiting
// deletion, in teardown or restore, or whose org owner is still suspended
// stays down.
type restoreGate struct {
	instances storage.InstanceStore
	guard     *orgguard.Guard
	claimer   ProjectOperationClaimer
}

// hold takes the project's lease for what opens it and looks again under it. ok is false for a project that stays
// down; only with ok is there a lease to release.
func (g restoreGate) hold(ctx context.Context, projectID string) (func(), bool, error) {
	if _, ok, err := g.servable(ctx, projectID); err != nil || !ok {
		return nil, false, err
	}
	release, claimed, err := g.claimer.Claim(ctx, projectID, OperationSuspensionRestore)
	if err != nil {
		return nil, false, fmt.Errorf(banClaimFailure, OperationSuspensionRestore, err)
	}
	if !claimed {
		return nil, false, fmt.Errorf(banBusyFormat, ErrProjectOperationRunning, projectID)
	}
	inst, ok, err := g.servable(ctx, projectID)
	if err != nil || !ok || deletionRecorded(inst) || bareDeletionRecorded(inst) {
		release()
		return nil, false, err
	}
	return release, true, nil
}

// servable is false, with no error, for a project that must stay down.
func (g restoreGate) servable(ctx context.Context, projectID string) (*domain.DatabaseInstance, bool, error) {
	inst, err := g.instances.FindByProjectID(projectID)
	if err != nil {
		return nil, false, fmt.Errorf(theProjectUnread, err)
	}
	if inst == nil || (domain.IsNotServable(inst.Status) && !domain.IsBetweenStates(inst.Status)) {
		return nil, false, nil
	}
	err = g.guard.CheckServingFresh(ctx, projectID)
	switch {
	case err == nil && inst.Status == string(domain.StatusRestoring):
		return nil, false, apphost.ErrProjectNotYet
	case err == nil:
		return inst, true, nil
	case errors.Is(err, orgguard.ErrOrgSuspended):
		return nil, false, nil
	default:
		return nil, false, err
	}
}

// SuspendedSites takes a suspended account's sites off their hostnames.
type SuspendedSites struct {
	router ProjectSiteRouter
	gate   restoreGate
}

func NewSuspendedSites(router ProjectSiteRouter, instances storage.InstanceStore, guard *orgguard.Guard, claimer ProjectOperationClaimer) *SuspendedSites {
	return &SuspendedSites{router: router, gate: restoreGate{instances, guard, claimerOrInProcess(claimer)}}
}

func (*SuspendedSites) Name() string { return "sites" }

func (s *SuspendedSites) Stop(ctx context.Context, projectID string) error {
	return s.router.UnrouteProjectSites(ctx, projectID)
}

func (s *SuspendedSites) Restore(ctx context.Context, projectID string) error {
	ctx = watchLease(ctx)
	release, ok, err := s.gate.hold(ctx, projectID)
	if !ok {
		return err
	}
	defer release()
	return s.router.RouteProjectSites(ctx, projectID)
}

type suspendedWorkloadStopper interface {
	SuspendProjectWorkloads(ctx context.Context, projectID string) error
	RestartFunctionRuntime(ctx context.Context, projectID string) error
}

// SuspendedWorkloads stops what the project runs besides its database: every
// app route and the function runtime, so functions and cron stop with it.
type SuspendedWorkloads struct {
	workloads suspendedWorkloadStopper
	gate      restoreGate
}

func NewSuspendedWorkloads(workloads suspendedWorkloadStopper, instances storage.InstanceStore, guard *orgguard.Guard, claimer ProjectOperationClaimer) *SuspendedWorkloads {
	return &SuspendedWorkloads{workloads: workloads, gate: restoreGate{instances, guard, claimerOrInProcess(claimer)}}
}

func (*SuspendedWorkloads) Name() string { return "function runtime" }

func (s *SuspendedWorkloads) Stop(ctx context.Context, projectID string) error {
	return s.workloads.SuspendProjectWorkloads(ctx, projectID)
}

// Restore starts the runtime again. The apps come back through their own resume.
func (s *SuspendedWorkloads) Restore(ctx context.Context, projectID string) error {
	ctx = watchLease(ctx)
	release, ok, err := s.gate.hold(ctx, projectID)
	if !ok {
		return err
	}
	defer release()
	return s.workloads.RestartFunctionRuntime(ctx, projectID)
}

// SuspendedEndpoints closes the project's public database port and read
// address, keeping the setting and the port, as a pause does; the unsuspend
// publishes them again.
type SuspendedEndpoints struct {
	instances storage.InstanceStore
	endpoints PublicEndpointReconciler
	gate      restoreGate
	claimer   ProjectOperationClaimer
}

// NewSuspendedEndpoints serves the public port of an unsuspended project under
// the same per-project lease the endpoint changes and an isolation hold; a nil
// claimer serialises inside this process.
func NewSuspendedEndpoints(instances storage.InstanceStore, endpoints PublicEndpointReconciler, guard *orgguard.Guard, claimer ProjectOperationClaimer) *SuspendedEndpoints {
	return &SuspendedEndpoints{instances: instances, endpoints: endpoints, gate: restoreGate{instances, guard, nil}, claimer: claimerOrInProcess(claimer)}
}

func (*SuspendedEndpoints) Name() string { return "public database port" }

func (s *SuspendedEndpoints) Stop(ctx context.Context, projectID string) error {
	inst, err := s.project(projectID)
	if err != nil || inst == nil {
		return err
	}
	return s.endpoints.Withdraw(ctx, inst)
}

// Restore publishes what an active or failed database serves; a paused
// project's port comes back with its resume.
func (s *SuspendedEndpoints) Restore(ctx context.Context, projectID string) error {
	if _, running, err := s.running(ctx, projectID); err != nil || !running {
		return err
	}
	release, claimed, err := s.claimer.Claim(ctx, projectID, OperationSuspensionRestore)
	if err != nil {
		return fmt.Errorf(banClaimFailure, OperationSuspensionRestore, err)
	}
	if !claimed {
		return fmt.Errorf(banBusyFormat, ErrProjectOperationRunning, projectID)
	}
	defer release()
	// Read again under the lease: the status the publish acts on is the one
	// held while nothing else changes it.
	inst, running, err := s.running(ctx, projectID)
	if err != nil || !running {
		return err
	}
	return s.endpoints.Publish(ctx, inst)
}

// running is the project when it is servable and its port may be published. A paused project's port comes back with
// its resume.
func (s *SuspendedEndpoints) running(ctx context.Context, projectID string) (*domain.DatabaseInstance, bool, error) {
	inst, ok, err := s.gate.servable(ctx, projectID)
	if err == nil && ok && domain.IsBetweenStates(inst.Status) {
		return nil, false, apphost.ErrProjectNotYet
	}
	if err != nil || !ok || !keepsItsPort(inst) {
		return nil, false, err
	}
	return inst, true, nil
}

// keepsItsPort is an active project, and a failed one on Kubernetes: a failed upgrade leaves the database and its
// public setting, the port is only a Service that waits for the database, and a project without the setting gets none.
// On a single host publishing starts the container, which for a failed project may be stopped on purpose.
func keepsItsPort(inst *domain.DatabaseInstance) bool {
	return inst.Status == string(domain.StatusActive) ||
		(inst.Status == string(domain.StageFailed) && modeOf(inst) == domain.ModeK8s)
}

func (s *SuspendedEndpoints) project(projectID string) (*domain.DatabaseInstance, error) {
	inst, err := s.instances.FindByProjectID(projectID)
	if err != nil {
		return nil, fmt.Errorf(theProjectUnread, err)
	}
	return inst, nil
}
